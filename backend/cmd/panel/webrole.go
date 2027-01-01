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
// else could share the upgrade or redeem a link issued for a lower role.
func promoteWebRole(ctx context.Context, tx *sql.Tx, keys []ownerKey, pin, target string) error {
	if len(keys) != 1 || keys[0].Fingerprint != pin || !keys[0].Approved || keys[0].Owner {
		return errors.New("expected a single approved non-owner passkey matching the fingerprint")
	}
	k := keys[0]
	var role string
	var all bool
	err := tx.QueryRowContext(ctx, `SELECT a.role,a.all_bots=1
 FROM web_access a JOIN web_credentials c ON c.access_id=a.id
 WHERE a.id=? AND c.id=? AND length(c.id)>0 AND length(c.public_key)>0 AND c.poll_hash IS NULL
 AND (a.expires_at IS NULL OR a.expires_at>unixepoch())
 AND NOT EXISTS (SELECT 1 FROM web_invites i WHERE i.access_id=a.id AND i.used_at IS NULL AND i.expires_at>unixepoch())
 AND NOT EXISTS (SELECT 1 FROM web_owner_grants w WHERE w.access_id=a.id OR w.credential_id=c.id)`,
		k.accessID, k.credentialID).Scan(&role, &all)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("expected an active access with completed enrollment and no outstanding invitation")
	}
	if err != nil {
		return err
	}
	var from string
	switch target {
	case webaccess.RoleManage:
		from = webaccess.RoleView
	case webaccess.RoleFull:
		// Full access would implicitly include every bot. Never widen a subset.
		if !all {
			return errors.New("full access requires an existing scope of all bots")
		}
		from = webaccess.RoleManage
	default:
		return errors.New("unknown web role")
	}
	if role == target {
		return nil
	}
	if role != from {
		return fmt.Errorf("expected current role %s", from)
	}

	// A viewer may have a dormant management grant. Never reactivate it.
	// Managers already have that scope and OAuth never gains a full role.
	r, err := tx.ExecContext(ctx, `UPDATE web_access SET role=?
 WHERE id=? AND role=? AND (expires_at IS NULL OR expires_at>unixepoch())
 AND (role='manage' OR NOT EXISTS
 (SELECT 1 FROM web_mcp_grants WHERE access_id=? AND role='manage' AND expires_at>unixepoch()))`, target, k.accessID, from, k.accessID)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("role change blocked, check expiry and outstanding management grants")
	}
	// Browser sessions resolve the live role. Require fresh authentication.
	if _, err = tx.ExecContext(ctx, "DELETE FROM web_sessions WHERE access_id=?", k.accessID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit(ts,key,source,action,object)
 VALUES(?,'panel-cli','cli',?,?)`, store.Now(), "web_role."+target, fmt.Sprint(k.accessID))
	return err
}
