package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/SnimanOff/UTBPanel/backend/internal/store"
	"github.com/SnimanOff/UTBPanel/backend/internal/webaccess"
)

// A role belongs to the access, not an individual key. Fail closed if anyone
// else could share the upgrade or redeem a link issued for a viewer.
func enableManagement(ctx context.Context, tx *sql.Tx, keys []ownerKey, pin string) error {
	if len(keys) != 1 || keys[0].Fingerprint != pin || !keys[0].Approved || keys[0].Owner {
		return errors.New("expected a single approved non-owner passkey matching the fingerprint")
	}
	k := keys[0]
	var role string
	err := tx.QueryRowContext(ctx, `SELECT a.role
 FROM web_access a JOIN web_credentials c ON c.access_id=a.id
 WHERE a.id=? AND c.id=? AND length(c.id)>0 AND length(c.public_key)>0 AND c.poll_hash IS NULL
 AND (a.expires_at IS NULL OR a.expires_at>unixepoch())
 AND NOT EXISTS (SELECT 1 FROM web_invites i WHERE i.access_id=a.id AND i.used_at IS NULL AND i.expires_at>unixepoch())
 AND NOT EXISTS (SELECT 1 FROM web_owner_grants w WHERE w.access_id=a.id OR w.credential_id=c.id)`,
		k.accessID, k.credentialID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("expected an active access with completed enrollment and no outstanding invitation")
	}
	if err != nil {
		return err
	}
	if role == webaccess.RoleManage {
		return nil
	}
	if role != webaccess.RoleView {
		return errors.New("only a viewer can be promoted to manager")
	}

	// Never reactivate a management grant that was capped by a role downgrade.
	// Existing read grants keep their original, signed-in scope.
	r, err := tx.ExecContext(ctx, `UPDATE web_access SET role='manage'
 WHERE id=? AND role='view' AND NOT EXISTS
 (SELECT 1 FROM web_mcp_grants WHERE access_id=? AND role='manage' AND expires_at>unixepoch())`, k.accessID, k.accessID)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("role change blocked, check outstanding management grants")
	}
	// Browser sessions resolve the live role. Require fresh authentication.
	if _, err = tx.ExecContext(ctx, "DELETE FROM web_sessions WHERE access_id=?", k.accessID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit(ts,key,source,action,object)
 VALUES(?,'panel-cli','cli','web_role.manage',?)`, store.Now(), fmt.Sprint(k.accessID))
	return err
}
