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
	f.runRole(t, "manage", ok)
}

func (f *accessFixture) runRole(t *testing.T, target string, ok bool) {
	t.Helper()
	var out bytes.Buffer
	rc := app.Run("panel", panelCommands(&out), []string{"web-role", target, "--name", f.a.Name, "--fingerprint", f.pin}, &out)
	if (ok && (rc != 0 || strings.TrimSpace(out.String()) != "web-role "+target+" ok")) || (!ok && rc != 1) {
		t.Fatalf("unexpected result for web-role %s (exit %d, want success %t): %.130s", target, rc, ok, out.String())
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

// Exercise the installed command against a real temporary panel.db. A full
// browser role may never imply owner rights or widen existing OAuth grants.
func TestWebRoleFull(t *testing.T) {
	for _, expiring := range []bool{false, true} {
		t.Run(fmt.Sprintf("expiring=%t", expiring), func(t *testing.T) {
			f := newAccessFixture(t, true)
			ctx := t.Context()
			f.exec(t, "UPDATE web_access SET role='manage'")
			if expiring {
				f.exec(t, "UPDATE web_access SET expires_at=unixepoch()+3600")
			}
			original, _, _, err := f.st.Lookup(ctx, f.session)
			if err != nil || original.Role != webaccess.RoleManage || !original.AllBots {
				t.Fatal("bad fixture", err)
			}
			// One existing viewer and one manager consent, just as on an active installation.
			for _, role := range []string{"view", "manage"} {
				f.exec(t, `INSERT INTO web_mcp_grants(id,access_id,credential_id,role,all_bots,bots,client_id,resource,redirect_uri,challenge,code_hash,code_until,access_until,created_at,expires_at)
                    SELECT ?,access_id,id,?,1,'[]','fixture','local','local','fixture',?,unixepoch(),unixepoch(),unixepoch(),unixepoch()+600 FROM web_credentials`, role, role, []byte(role))
			}
			f.exec(t, "INSERT INTO web_access(name,role,all_bots,created_at) VALUES('other','full',1,unixepoch())")
			f.exec(t, "INSERT INTO web_credentials(id,access_id,public_key,alg,code,approved,created_at) SELECT x'99',id,x'1234',-7,'ok',1,unixepoch() FROM web_access WHERE name='other'")
			f.exec(t, "INSERT INTO web_owner_grants SELECT id,access_id,unixepoch() FROM web_credentials WHERE id=x'99'")
			f.exec(t, "INSERT INTO web_sessions SELECT x'77',id,access_id,unixepoch(),unixepoch()+60 FROM web_credentials WHERE id=x'99'")
			f.runRole(t, "full", true)
			if _, _, _, err = f.st.Lookup(ctx, f.session); err == nil {
				t.Fatal("manager session inherited full role")
			}
			cookie, err := f.st.Session(ctx, f.cred.ID, f.a.ID, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			f.runRole(t, "full", true)
			a, id, owner, err := f.st.Lookup(ctx, cookie)
			if err != nil || owner || a.Role != webaccess.RoleFull || !a.AllBots || a.ID != original.ID || a.Name != original.Name || !bytes.Equal(id, f.cred.ID) || !slices.Equal(a.Bots, original.Bots) {
				t.Fatal("expected same access, full role and no owner rights", err)
			}
			if (a.ExpiresAt == nil) != (original.ExpiresAt == nil) || (a.ExpiresAt != nil && !a.ExpiresAt.Equal(*original.ExpiresAt)) {
				t.Fatal("expiry changed")
			}
			f.count(t, "SELECT count(*) FROM web_owner_grants", 1)
			f.count(t, "SELECT count(*) FROM web_owner_grants WHERE credential_id=x'99'", 1)
			f.count(t, "SELECT count(*) FROM web_sessions WHERE token_hash=x'77' AND credential_id=x'99'", 1)
			f.count(t, "SELECT count(*) FROM web_mcp_grants WHERE id=role AND all_bots=1 AND bots='[]'", 2)
			f.count(t, "SELECT count(*) FROM audit WHERE source='cli' AND key='panel-cli' AND action='web_role.full' AND object=CAST((SELECT id FROM web_access WHERE name='workstation') AS TEXT)", 1)
			f.count(t, "SELECT count(*) FROM audit WHERE action LIKE 'web_owner.%'", 0)
		})
	}
}

func TestWebRoleFullRefusesUnsafeChange(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"fingerprint", ""},
		{"ambiguous", "INSERT INTO web_access(name,role,all_bots,created_at) VALUES('workstation','manage',1,unixepoch())"},
		{"subset", "UPDATE web_access SET all_bots=0,bots='[12,35]'"},
		{"emptyScope", "UPDATE web_access SET all_bots=0"},
		{"inconsistentFull", "UPDATE web_access SET all_bots=0,role='full'"},
		{"viewer", "UPDATE web_access SET role='view'"},
		{"expired", "UPDATE web_access SET expires_at=unixepoch()-1"},
		{"extraKey", "INSERT INTO web_credentials SELECT x'99',access_id,public_key,alg,sign_count,code,1,NULL,device,ip,created_at,last_used FROM web_credentials"},
		{"unapproved", "UPDATE web_credentials SET approved=0"},
		{"pendingPoll", "UPDATE web_credentials SET poll_hash=x'32'"},
		{"emptyKey", "UPDATE web_credentials SET public_key=x''"},
		{"invite", "INSERT INTO web_invites SELECT x'1234',id,unixepoch()+900,NULL FROM web_access"},
		{"ownerMarker", "INSERT INTO web_owner_grants SELECT id,access_id,unixepoch() FROM web_credentials"},
		{"auditFailure", "CREATE TRIGGER broken BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT,'no audit'); END"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccessFixture(t, true)
			f.exec(t, "UPDATE web_access SET role='manage'")
			if tc.sql != "" {
				f.exec(t, tc.sql)
			} else {
				f.pin = strings.Repeat("0", 64)
			}
			if tc.name == "emptyKey" {
				f.pin = fmt.Sprintf("%x", sha256.Sum256(nil))
			}
			f.exec(t, "CREATE TEMP TABLE initial_access AS SELECT * FROM web_access")
			f.runRole(t, "full", false)
			f.count(t, "SELECT count(*) FROM web_sessions", 1)
			f.count(t, "SELECT count(*) FROM audit WHERE action='web_role.full'", 0)
			f.count(t, "SELECT count(*) FROM web_access WHERE role='full' AND all_bots=1", 0)
			var changed int
			if err := f.st.DB.W.QueryRowContext(t.Context(), "SELECT count(*) FROM (SELECT * FROM initial_access EXCEPT SELECT * FROM web_access)").Scan(&changed); err != nil || changed != 0 {
				t.Fatal("access changed on rejected command", err)
			}
		})
	}
}
