package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SnimanOff/UTBPanel/backend/internal/app"
	"github.com/SnimanOff/UTBPanel/backend/internal/store"
	"github.com/SnimanOff/UTBPanel/backend/internal/store/migrations"
	"github.com/SnimanOff/UTBPanel/backend/internal/webaccess"
)

type accessFixture struct {
	st           *webaccess.Store
	a            webaccess.Access
	cred         webaccess.Credential
	pin, session string
}

func newAccessFixture(t *testing.T, all bool) *accessFixture {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TGPANEL_CONFIG", "")
	t.Setenv("TGPANEL_PANEL_DATA_DIR", dir)
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(dir, "panel.db"), migrations.Panel())
	if err != nil {
		t.Fatal(err)
	}
	closeOwnerDB(t, db)
	st := &webaccess.Store{DB: db}
	a := webaccess.Access{Name: "workstation", Role: webaccess.RoleView, AllBots: all}
	if !all {
		a.Bots = []int64{12, 35}
		a.ExpiresAt = webaccess.Until(7)
	}
	a, invite, err := st.Create(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	cred := webaccess.Credential{ID: []byte("desktop-id"), PublicKey: []byte("test-workstation-public-key"), Alg: -7}
	poll, err := st.Enroll(ctx, invite, a.ID, cred, "private-words", "browser", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Approve(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
	if state, _, e := st.Poll(ctx, poll); e != nil || state != "approved" {
		t.Fatal(state, e)
	}
	cookie, err := st.Session(ctx, cred.ID, a.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return &accessFixture{st: st, a: a, cred: cred, pin: fmt.Sprintf("%x", sha256.Sum256(cred.PublicKey)), session: cookie}
}

func (f *accessFixture) run(t *testing.T, ok bool) {
	t.Helper()
	var out bytes.Buffer
	rc := app.Run("panel", panelCommands(&out), []string{"web-role", "manage", "--name", f.a.Name, "--fingerprint", f.pin}, &out)
	if (rc == 0) != ok || (!ok && strings.Contains(out.String(), "usage: panel <command>")) {
		t.Fatalf("unexpected result for web-role manage (exit %d, want success %t): %.130s", rc, ok, out.String())
	}
	if strings.Contains(out.String(), f.pin) || strings.Contains(out.String(), "private-words") || strings.Contains(out.String(), f.session) {
		t.Fatal("command echoed sensitive parameters")
	}
}

func (f *accessFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.st.DB.W.ExecContext(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *accessFixture) count(t *testing.T, sql string, want int) {
	t.Helper()
	var got int
	if err := f.st.DB.R.QueryRowContext(t.Context(), sql).Scan(&got); err != nil || got != want {
		t.Fatalf("expected %d, got %d: %v", want, got, err)
	}
}

func TestWebRoleManage(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprintf("all=%t", all), func(t *testing.T) {
			ctx := t.Context()
			f := newAccessFixture(t, all)
			other, invite, err := f.st.Create(ctx, webaccess.Access{Name: "another", Role: webaccess.RoleFull, AllBots: true})
			if err != nil {
				t.Fatal(err)
			}
			k := webaccess.Credential{ID: []byte("other-id"), PublicKey: []byte("other-public"), Alg: -7}
			if _, err = f.st.Enroll(ctx, invite, other.ID, k, "other", "test", ""); err != nil {
				t.Fatal(err)
			}
			if err = f.st.Approve(ctx, k.ID); err != nil {
				t.Fatal(err)
			}
			otherSession, err := f.st.Session(ctx, k.ID, other.ID, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			f.exec(t, "INSERT INTO web_owner_grants VALUES(?,?,unixepoch())", k.ID, other.ID)
			f.run(t, true)
			if _, _, _, err = f.st.Lookup(ctx, f.session); err == nil {
				t.Fatal("old session silently promoted")
			}
			if a, _, _, e := f.st.Lookup(ctx, otherSession); e != nil || a.Role != webaccess.RoleFull {
				t.Fatal("other access changed")
			}
			fresh, err := f.st.Session(ctx, f.cred.ID, f.a.ID, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			f.run(t, true)
			a, id, owner, err := f.st.Lookup(ctx, fresh)
			if err != nil || owner || a.Role != webaccess.RoleManage || !bytes.Equal(id, f.cred.ID) || a.AllBots != all || !slices.Equal(a.Bots, f.a.Bots) {
				t.Fatal("new session does not match expected scope", err)
			}
			if (a.ExpiresAt == nil) != (f.a.ExpiresAt == nil) || (a.ExpiresAt != nil && !a.ExpiresAt.Equal(*f.a.ExpiresAt)) {
				t.Fatal("expiry changed")
			}
			f.count(t, "SELECT count(*) FROM web_owner_grants WHERE access_id=(SELECT id FROM web_access WHERE name='another')", 1)
			f.count(t, "SELECT count(*) FROM web_owner_grants", 1)
			f.count(t, "SELECT count(*) FROM audit WHERE source='cli' AND key='panel-cli' AND action='web_role.manage' AND object=CAST((SELECT id FROM web_access WHERE name='workstation') AS TEXT)", 1)
		})
	}
}

func TestWebRoleRefusesUnsafeChange(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"fingerprint", ""},
		{"ambiguous", "INSERT INTO web_access(name,role,created_at) VALUES('workstation','view',unixepoch())"},
		{"extraKey", "INSERT INTO web_credentials SELECT x'99',access_id,public_key,alg,sign_count,code,0,NULL,device,ip,created_at,last_used FROM web_credentials"},
		{"unapproved", "UPDATE web_credentials SET approved=0"},
		{"pendingPoll", "UPDATE web_credentials SET poll_hash=x'32'"},
		{"emptyKey", "UPDATE web_credentials SET public_key=x''"},
		{"invite", "INSERT INTO web_invites SELECT x'1234',id,unixepoch()+900,NULL FROM web_access"},
		{"ownerMarker", "INSERT INTO web_owner_grants SELECT id,access_id,unixepoch() FROM web_credentials"},
		{"oldManageGrant", `INSERT INTO web_mcp_grants(id,access_id,credential_id,role,all_bots,bots,client_id,resource,redirect_uri,challenge,code_hash,code_until,access_until,created_at,expires_at)
			SELECT 'fixture',access_id,id,'manage',0,'[12]','fixture','local','local','fixture',x'44',unixepoch(),unixepoch(),unixepoch(),unixepoch()+600 FROM web_credentials`},
		{"expired", "UPDATE web_access SET expires_at=unixepoch()-1"},
		{"full", "UPDATE web_access SET role='full',all_bots=1"},
		{"auditFailure", "CREATE TRIGGER broken BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT,'no audit'); END"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccessFixture(t, false)
			if tc.sql != "" {
				f.exec(t, tc.sql)
			} else {
				f.pin = strings.Repeat("0", 64)
			}
			if tc.name == "emptyKey" {
				f.pin = fmt.Sprintf("%x", sha256.Sum256(nil))
			}
			f.run(t, false)
			f.count(t, "SELECT count(*) FROM web_access WHERE role='manage'", 0)
			f.count(t, "SELECT count(*) FROM audit WHERE action='web_role.manage'", 0)
			f.count(t, "SELECT count(*) FROM web_sessions", 1)
		})
	}
}
