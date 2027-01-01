package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SnimanOff/UTBPanel/backend/internal/app"
	"github.com/SnimanOff/UTBPanel/backend/internal/store"
	"github.com/SnimanOff/UTBPanel/backend/internal/store/migrations"
	"github.com/SnimanOff/UTBPanel/backend/internal/webaccess"
)

// Use the actual command dispatcher and a private temporary database.
func ownerCLI(t *testing.T, dir string, args ...string) ([]byte, error) {
	t.Helper()
	t.Setenv("TGPANEL_CONFIG", "")
	t.Setenv("TGPANEL_PANEL_DATA_DIR", dir)
	var out bytes.Buffer
	code := app.Run("panel", panelCommands(&out), append([]string{"web-owner"}, args...), &out)
	if code != 0 {
		return out.Bytes(), fmt.Errorf("panel exited with status %d", code)
	}
	return out.Bytes(), nil
}

func closeOwnerDB(t *testing.T, db *store.DB) {
	t.Helper()
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestPanelWebOwnerDispatch(t *testing.T) {
	out, err := ownerCLI(t, t.TempDir(), "unknown")
	if err == nil || !strings.Contains(string(out), "usage: panel <command>") {
		t.Fatal("expected normal dispatch failure")
	}
	for _, op := range []string{"status", "grant", "revoke"} {
		if !strings.Contains(string(out), "web-owner "+op+" ") {
			t.Fatalf("command missing: %s", op)
		}
	}
}

func TestPanelWebOwnerCLI(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "panel.db"), migrations.Panel())
	if err != nil {
		t.Fatal(err)
	}
	closeOwnerDB(t, db)
	st := webaccess.Store{DB: db}
	a, invite, err := st.Create(ctx, webaccess.Access{Name: "phone-fixture", Role: webaccess.RoleFull, AllBots: true})
	if err != nil {
		t.Fatal(err)
	}
	key := webaccess.Credential{ID: []byte("synthetic-key-id"), PublicKey: []byte("synthetic-public-key"), Alg: -7}
	if _, err = st.Enroll(ctx, invite, a.ID, key, "private-words", "synthetic-device", ""); err != nil {
		t.Fatal(err)
	}
	if err = st.Approve(ctx, key.ID); err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(key.PublicKey))
	check := func(want bool) {
		t.Helper()
		out, err := ownerCLI(t, dir, "status", "--name", a.Name)
		if err != nil {
			t.Fatalf("web-owner status: %v: %s", err, out)
		}
		var rows []struct {
			Fingerprint string
			Eligible    bool
			Owner       bool
			Sessions    int
		}
		if json.Unmarshal(out, &rows) != nil || len(rows) != 1 || !rows[0].Eligible || rows[0].Owner != want || rows[0].Fingerprint != pin || rows[0].Sessions != 0 {
			t.Fatal("wrong owner status")
		}
		if strings.Contains(string(out), "synthetic-") || strings.Contains(string(out), "private-words") {
			t.Fatal("credential details in status")
		}
	}
	check(false)
	for _, args := range [][]string{
		{"grant", "--name", a.Name},
		{"grant", "--name", a.Name, "--fingerprint", pin[:8]},
		{"grant", "--name", a.Name, "--fingerprint", strings.Repeat("0", 64)},
		{"grant", "--name", "unrelated", "--fingerprint", pin},
		{"grant", "--name", a.Name, "--fingerprint", pin, "extra"},
	} {
		if _, err = ownerCLI(t, dir, args...); err == nil {
			t.Fatal("accepted invalid grant")
		}
	}
	check(false)
	for _, op := range []string{"grant", "grant", "revoke", "revoke"} {
		out, err := ownerCLI(t, dir, op, "--name", a.Name, "--fingerprint", pin)
		if err != nil {
			t.Fatalf("web-owner %s: %v: %s", op, err, out)
		}
		if strings.Contains(string(out), pin) {
			t.Error("fingerprint echoed by write")
		}
		check(op == "grant")
	}
	var count int
	if err = db.R.QueryRow("SELECT count(*) FROM audit WHERE source='cli' AND action IN ('web_owner.grant','web_owner.revoke') AND details NOT LIKE ?", "%"+pin+"%").Scan(&count); err != nil || count != 2 {
		t.Fatalf("audit changes %d: %v", count, err)
	}
	if got, err := st.Get(ctx, a.ID); err != nil || got.Role != webaccess.RoleFull || !got.AllBots || got.ExpiresAt != nil {
		t.Fatal("underlying web role changed")
	}
}

func TestPanelWebOwnerRequiresInstalledPanel(t *testing.T) {
	dir := t.TempDir()
	out, err := ownerCLI(t, dir, "status", "--name", "phone-fixture")
	if err == nil || !strings.Contains(string(out), "panel.db") {
		t.Fatal("missing database should be reported")
	}
	if _, err = os.Stat(filepath.Join(dir, "panel.db")); !os.IsNotExist(err) {
		t.Fatal("created database")
	}
}

func TestPanelWebOwnerEligibility(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "panel.db"), migrations.Panel())
	if err != nil {
		t.Fatal(err)
	}
	closeOwnerDB(t, db)
	st := webaccess.Store{DB: db}
	a, token, err := st.Create(ctx, webaccess.Access{Name: "phone-fixture", Role: webaccess.RoleFull, AllBots: true})
	if err != nil {
		t.Fatal(err)
	}
	cred := webaccess.Credential{ID: []byte("mobile"), PublicKey: []byte("approved-test-phone"), Alg: -7}
	if _, err = st.Enroll(ctx, token, a.ID, cred, "private", "phone", ""); err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(cred.PublicKey))
	run := func(operation string, ok bool) {
		t.Helper()
		out, err := ownerCLI(t, dir, operation, "--name", a.Name, "--fingerprint", pin)
		if (err == nil) != ok || strings.Contains(string(out), "usage: panel <command>") {
			t.Fatalf("expected supported operation %s success=%t, result %s", operation, ok, out)
		}
	}
	execSQL := func(q string) {
		t.Helper()
		if _, err = db.W.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	run("grant", false)
	if err = st.Approve(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"role='view'", "role='manage'", "all_bots=0", "expires_at=unixepoch()-1"} {
		execSQL("UPDATE web_access SET " + change)
		run("grant", false)
		execSQL("UPDATE web_access SET role='full',all_bots=1,expires_at=NULL")
	}
	if _, _, err = st.Create(ctx, webaccess.Access{Name: a.Name, Role: webaccess.RoleFull, AllBots: true}); err != nil {
		t.Fatal(err)
	}
	run("grant", false)
	execSQL("DELETE FROM web_access WHERE id>1")
	execSQL("CREATE TRIGGER reject_audit BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT,'audit unavailable'); END;")
	run("grant", false)
	execSQL("DROP TRIGGER reject_audit")
	verify := func(want int) {
		t.Helper()
		var n int
		if err = db.R.QueryRowContext(ctx, "SELECT COUNT(*) FROM web_owner_grants").Scan(&n); err != nil || n != want {
			t.Fatalf("owner rows %d want %d: %v", n, want, err)
		}
	}
	verify(0)
	run("grant", true)
	verify(1)
	execSQL("UPDATE web_access SET role='manage'")
	execSQL("UPDATE web_access SET role='full'")
	verify(0)
	run("grant", true)
	execSQL("UPDATE web_credentials SET approved=0")
	verify(0)
	if err = st.Approve(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
	run("grant", true)
	if err = st.RemoveCredential(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
	verify(0)
}
