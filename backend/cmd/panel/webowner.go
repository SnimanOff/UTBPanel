package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/SnimanOff/UTBPanel/backend/internal/app"
	"github.com/SnimanOff/UTBPanel/backend/internal/config"
	"github.com/SnimanOff/UTBPanel/backend/internal/store"
)

// Only the local administrator command may change owner grants. There is
// deliberately no grant operation in the web, bot, or MCP APIs.
type ownerKey struct {
	Fingerprint  string `json:"fingerprint"`
	Approved     bool   `json:"approved"`
	Eligible     bool   `json:"eligible"`
	Owner        bool   `json:"owner"`
	Sessions     int    `json:"sessions"`
	credentialID []byte
	accessID     int64
}

func ownerKeys(ctx context.Context, tx *sql.Tx, name string) ([]ownerKey, error) {
	var accessID int64
	var eligible bool
	if err := tx.QueryRowContext(ctx, `SELECT id,role='full' AND all_bots=1 AND (expires_at IS NULL OR expires_at>unixepoch())
   FROM web_access WHERE name=? AND (SELECT count(*) FROM web_access WHERE name=?)=1`, name, name).Scan(&accessID, &eligible); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("expected exactly one matching web access")
		}
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.id,c.public_key,c.approved,g.credential_id IS NOT NULL,
  (SELECT count(*) FROM web_owner_sessions os JOIN web_sessions s ON s.token_hash=os.token_hash
    WHERE os.credential_id=c.id AND s.expires_at>unixepoch())
 FROM web_credentials c LEFT JOIN web_owner_grants g ON g.credential_id=c.id AND g.access_id=c.access_id
 WHERE c.access_id=? ORDER BY c.created_at,c.id`, accessID)
	if err != nil {
		return nil, err
	}
	keys := []ownerKey{}
	for rows.Next() {
		k := ownerKey{accessID: accessID}
		var public []byte
		if err := rows.Scan(&k.credentialID, &public, &k.Approved, &k.Owner, &k.Sessions); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		k.Fingerprint = fmt.Sprintf("%x", sha256.Sum256(public))
		k.Eligible = eligible && k.Approved && len(public) > 0 && len(k.credentialID) > 0
		keys = append(keys, k)
	}
	return keys, errors.Join(rows.Err(), rows.Close())
}

func changeOwner(ctx context.Context, tx *sql.Tx, keys []ownerKey, operation, fp string) error {
	var target *ownerKey
	for i := range keys {
		if keys[i].Fingerprint == fp {
			if target != nil {
				return errors.New("ambiguous public key fingerprint")
			}
			target = &keys[i]
		}
	}
	if target == nil {
		return errors.New("expected a matching public key fingerprint")
	}
	if operation == "grant" && !target.Eligible {
		return errors.New("an approved passkey on active full access to all bots is required")
	}
	if target.Owner == (operation == "grant") {
		return nil
	}
	switch operation {
	case "grant":
		if _, err := tx.ExecContext(ctx, "INSERT INTO web_owner_grants(credential_id,access_id,granted_at) VALUES(?,?,unixepoch())", target.credentialID, target.accessID); err != nil {
			return err
		}
	case "revoke":
		if _, err := tx.ExecContext(ctx, "DELETE FROM web_owner_grants WHERE credential_id=? AND access_id=?", target.credentialID, target.accessID); err != nil {
			return err
		}
	default:
		return errors.New("unknown owner operation")
	}
	// The assignment and its audit record must either both commit or both fail.
	_, err := tx.ExecContext(ctx, `INSERT INTO audit(ts,key,source,action,object)
     VALUES(?,'panel-cli','cli',?,?)`, store.Now(), "web_owner."+operation, fmt.Sprint(target.accessID))
	return err
}

// All local web access commands use the same installed database check,
// exact name lookup and transaction. Only status may omit the fingerprint.
func webKeyCommand(command string, out io.Writer) func(context.Context, []string) error {
	status := command == "web-owner status"
	return func(ctx context.Context, args []string) error {
		fs := flag.NewFlagSet(command, flag.ContinueOnError)
		cf := app.AddConfigFlags(fs)
		name := fs.String("name", "", "exact web access name")
		pin := fs.String("fingerprint", "", "full SHA-256 fingerprint of the registered public key (lowercase hex)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 || strings.TrimSpace(*name) == "" || (status && *pin != "") || (!status && len(*pin) != 64) {
			return errors.New("specify an exact name and, for changes, the full public key fingerprint")
		}
		cfg := config.DefaultPanel()
		if done, err := cf.Load(&cfg); err != nil || done {
			return err
		}
		path := filepath.Join(cfg.DataDir, "panel.db")
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			return errors.New("existing panel.db required")
		}
		// The running panel applies migrations. A status query must not initialize a new installation.
		db, err := store.Open(ctx, path, nil)
		if err != nil {
			return err
		}
		var keys []ownerKey
		err = db.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			keys, err = ownerKeys(ctx, tx, *name)
			if err != nil || status {
				return err
			}
			switch command {
			case "web-role manage", "web-role full":
				return promoteWebRole(ctx, tx, keys, *pin, strings.TrimPrefix(command, "web-role "))
			case "web-owner grant", "web-owner revoke":
				return changeOwner(ctx, tx, keys, strings.TrimPrefix(command, "web-owner "), *pin)
			default:
				return errors.New("unknown web key command")
			}
		})
		if err := errors.Join(err, db.Close()); err != nil {
			return err
		}
		if status {
			return json.NewEncoder(out).Encode(keys)
		}
		_, err = fmt.Fprintln(out, command, "ok")
		return err
	}
}
