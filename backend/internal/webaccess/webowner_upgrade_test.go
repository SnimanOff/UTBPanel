package webaccess

import (
	"bytes"
	"io/fs"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/SnimanOff/UTBPanel/backend/internal/store"
	"github.com/SnimanOff/UTBPanel/backend/internal/store/migrations"
)

// Start with the actual schema shipped before passkey owners. A panel
// restart must not promote, discard or reissue the sessions being migrated.
func TestWebOwnerUpgradeFromSchema15(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	all := migrations.Panel()
	names, err := fs.Glob(all, "*.sql")
	must(err)
	if len(names) < 16 || names[15] != "0016_web_owners.sql" {
		t.Fatal("expected passkey owner migration at 16")
	}
	old := fstest.MapFS{}
	for _, name := range names[:15] {
		data, err := fs.ReadFile(all, name)
		must(err)
		old[name] = &fstest.MapFile{Data: data}
	}
	path := filepath.Join(t.TempDir(), "panel.db")
	db, err := store.Open(ctx, path, old)
	must(err)
	t.Cleanup(func() { _ = db.Close() })
	st := &Store{DB: db}
	a, invite, err := st.Create(ctx, Access{Name: "Fixture", Role: RoleFull, AllBots: true})
	must(err)
	c := Credential{ID: random(16), PublicKey: random(32), Alg: algES256}
	_, err = st.Enroll(ctx, invite, a.ID, c, "code", "fixture", "")
	must(err)
	must(st.Approve(ctx, c.ID))
	var sessions [2]string
	for i := range sessions {
		sessions[i], err = st.Session(ctx, c.ID, a.ID, "", 0)
		must(err)
	}
	_, err = db.W.ExecContext(ctx, `INSERT INTO web_mcp_grants
	(id,access_id,credential_id,role,all_bots,bots,client_id,resource,redirect_uri,challenge,code_hash,code_until,created_at,expires_at)
	VALUES('fixture',?,?,'manage',1,'[]','client','resource','redirect','challenge',?,unixepoch()+60,unixepoch(),unixepoch()+3600)`,
		a.ID, c.ID, random(32))
	must(err)
	must(store.Migrate(ctx, db.W, all))
	must(store.Migrate(ctx, db.W, all))
	var n int
	must(db.R.QueryRowContext(ctx, "SELECT count(*) FROM web_owner_grants").Scan(&n))
	if n != 0 {
		t.Fatal("automatic grant on upgrade")
	}
	_, err = db.W.ExecContext(ctx, "INSERT INTO web_owner_grants(credential_id, access_id, granted_at) VALUES (?,?,unixepoch())", c.ID, a.ID)
	must(err)
	must(store.Migrate(ctx, db.W, all))
	for _, token := range sessions {
		got, cred, owner, err := st.Lookup(ctx, token)
		must(err)
		if got.ID != a.ID || got.Role != RoleFull || !got.AllBots || !bytes.Equal(cred, c.ID) || owner {
			t.Fatal("changed session after upgrade")
		}
	}
	must(db.R.QueryRowContext(ctx, "SELECT count(*) FROM web_mcp_grants WHERE id='fixture' AND role='manage' AND access_id=? AND credential_id=?", a.ID, c.ID).Scan(&n))
	if n != 1 {
		t.Fatal("changed existing delegation")
	}
	must(db.R.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&n))
	if n != 0 {
		t.Fatal("broken references after upgrade")
	}
}
