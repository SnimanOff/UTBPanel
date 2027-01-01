package webaccess

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
)

type loginFixture struct {
	*Service
	h      http.Handler
	key    *ecdsa.PrivateKey
	cred   Credential
	access Access
	client string
	query  url.Values
}

func loginTest(t *testing.T) *loginFixture {
	t.Helper()
	s := testWeb(t)
	enableWeb(t, s, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := api.CallerFrom(r.Context())
		if c.IsOwner() || c.Scope == nil || c.Source != api.SourceMCP || !strings.HasPrefix(c.Serial, "codex:") || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("wrong caller identity or forwarded credentials")
		}
		api.WriteJSON(w, 200, map[string]any{"serial": c.Serial, "role": c.Scope.Role, "first": c.SeesBot(22), "second": c.SeesBot(42)})
	}))
	h := s.Handler()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	a, invite, err := s.Store.Create(ctx, Access{Name: "fixture", Role: RoleManage, Bots: []int64{22}})
	if err != nil {
		t.Fatal(err)
	}
	cred := Credential{ID: random(16), PublicKey: pub, Alg: algES256}
	if _, err = s.Store.Enroll(ctx, invite, a.ID, cred, "code", "test", ""); err != nil {
		t.Fatal(err)
	}
	if err = s.Store.Approve(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
	client := registerWeb(t, h, testCallback)
	return &loginFixture{s, h, key, cred, a, client, authorizeParams(client)}
}

func (f *loginFixture) freshApproval(t *testing.T) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"request": f.query.Encode()})
	w := request(f.h, "POST", "/web/codex/begin", string(body), "Origin", testOrigin, "X-Panel", "1", "Content-Type", "application/json")
	m := readJSON(t, w, 200)
	opts, _ := m["public_key"].(map[string]any)
	if opts["userVerification"] != "required" || opts["rpId"] != "panel.example" {
		t.Fatal("missing verified passkey requirement")
	}
	cd, _ := json.Marshal(map[string]any{"type": "webauthn.get", "origin": testOrigin, "challenge": opts["challenge"]})
	ad := append(hash("panel.example"), 5, 0, 0, 0, 0)
	digest := sha256.Sum256(append(ad, hash(string(cd))...))
	sig, err := ecdsa.SignASN1(rand.Reader, f.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"request": f.query.Encode(), "challenge_id": m["challenge_id"], "id": b64.EncodeToString(f.cred.ID), "client_data_json": b64.EncodeToString(cd), "authenticator_data": b64.EncodeToString(ad), "signature": b64.EncodeToString(sig)}
}

func (f *loginFixture) finish(data map[string]any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(data)
	return request(f.h, "POST", "/web/codex/finish", string(raw), "Origin", testOrigin, "X-Panel", "1", "Content-Type", "application/json")
}

func (f *loginFixture) grant(t *testing.T) url.Values {
	t.Helper()
	data := f.freshApproval(t)
	w := f.finish(data)
	m := readJSON(t, w, 200)
	if w.Header().Get("Set-Cookie") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("approval must not create web session or be cached")
	}
	u, err := url.Parse(m["redirect"].(string))
	if err != nil || u.Query().Get("code") == "" || u.Query().Get("state") != "fixture-state" || !strings.HasPrefix(u.String(), testCallback+"?") || u.Query().Get("access_token") != "" {
		t.Fatal("incorrect return to local client")
	}
	if again := f.finish(data); again.Code != 400 {
		t.Fatalf("challenge reused: %d", again.Code)
	}
	return url.Values{"client_id": {f.client}, "redirect_uri": {testCallback}, "grant_type": {"authorization_code"}, "code": {u.Query().Get("code")}, "code_verifier": {strings.Repeat("x", 50)}, "resource": {testResource}}
}

func (f *loginFixture) exchange(p url.Values) *httptest.ResponseRecorder {
	return request(f.h, "POST", "/oauth/token", p.Encode(), "Content-Type", "application/x-www-form-urlencoded")
}

func (f *loginFixture) mcp(token string) *httptest.ResponseRecorder {
	return request(f.h, "POST", "/codex/mcp", "{}", "Authorization", "Bearer "+token, "Content-Type", "application/json")
}

func (f *loginFixture) tokens(t *testing.T) (string, string) {
	t.Helper()
	w := f.exchange(f.grant(t))
	m := readJSON(t, w, 200)
	if w.Header().Get("Cache-Control") != "no-store" || m["scope"] != "bots" || m["token_type"] != "Bearer" || m["expires_in"].(float64) > 900 {
		t.Fatal("bad token response")
	}
	return m["access_token"].(string), m["refresh_token"].(string)
}

func TestCodexPasskeyGrantLifecycle(t *testing.T) {
	f := loginTest(t)
	access, refresh := f.tokens(t)
	m := readJSON(t, f.mcp(access), 200)
	if m["role"] != "manage" || m["first"] != true || m["second"] != false {
		t.Fatal("scope")
	}
	if f.mcp(refresh).Code != 401 {
		t.Fatal("refresh token accepted as bearer")
	}
	if w := request(f.h, "GET", "/api/ping", "", "Authorization", "Bearer "+access); w.Code != 401 {
		t.Fatal("bearer accepted by web API")
	}
	cookie, err := f.Store.Session(t.Context(), f.cred.ID, f.access.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if w := request(f.h, "POST", "/codex/mcp", "{}", "Cookie", CookieName+"="+cookie); w.Code != 401 {
		t.Fatal("web session accepted by MCP")
	}
	if _, err := f.Store.DB.W.Exec("UPDATE web_access SET role='view',bots='[42]' WHERE id=?", f.access.ID); err != nil {
		t.Fatal(err)
	}
	restricted := readJSON(t, f.mcp(access), 200)
	if restricted["role"] != "view" || restricted["first"] != false || restricted["second"] != false {
		t.Fatal("grant expanded or did not follow restrictions")
	}
	view := request(f.h, "GET", "/web/codex", "", "Cookie", CookieName+"="+cookie)
	sessions := readJSON(t, view, 200)["connections"].([]any)
	if len(sessions) != 1 || strings.Contains(view.Body.String(), access) || strings.Contains(view.Body.String(), refresh) {
		t.Fatal("unsafe or missing connections list")
	}
	id := sessions[0].(map[string]any)["id"].(string)
	revoke := "/web/codex/" + id + "/revoke"
	if w := request(f.h, "POST", revoke, "{}", "Cookie", CookieName+"="+cookie); w.Code != 403 {
		t.Fatal("missing CSRF check")
	}
	w := request(f.h, "POST", revoke, "{}", "Origin", testOrigin, "X-Panel", "1", "Content-Type", "application/json", "Cookie", CookieName+"="+cookie)
	if w.Code != 204 || f.mcp(access).Code != 401 {
		t.Fatal("revocation not enforced", w.Code)
	}
	if f.exchange(url.Values{"client_id": {f.client}, "grant_type": {"refresh_token"}, "refresh_token": {refresh}}).Code != 400 {
		t.Fatal("revoked grant can refresh")
	}
}

func TestCodexCodeBindingAndReplay(t *testing.T) {
	f := loginTest(t)
	p := f.grant(t)
	for k, v := range map[string]string{"redirect_uri": "http://127.0.0.1:4567/callback", "code_verifier": strings.Repeat("b", 50), "resource": testOrigin + "/api", "client_id": "other", "code": "invalid"} {
		saved := p.Get(k)
		p.Set(k, v)
		if f.exchange(p).Code != 400 {
			t.Errorf("%s not bound", k)
		}
		p.Set(k, saved)
	}
	token := readJSON(t, f.exchange(p), 200)["access_token"].(string)
	if f.exchange(p).Code != 400 || f.mcp(token).Code != 401 {
		t.Fatal("replayed code did not invalidate grant")
	}
}

func TestCodexRefreshRotationAndRevocation(t *testing.T) {
	f := loginTest(t)
	access, refresh := f.tokens(t)
	p := url.Values{"client_id": {f.client}, "grant_type": {"refresh_token"}, "refresh_token": {refresh}, "resource": {testResource}}
	m := readJSON(t, f.exchange(p), 200)
	next := m["access_token"].(string)
	if refresh == m["refresh_token"] || f.mcp(access).Code != 401 || f.mcp(next).Code != 200 {
		t.Fatal("did not rotate tokens")
	}
	if f.exchange(p).Code != 400 || f.mcp(next).Code != 401 {
		t.Fatal("refresh replay must revoke grant")
	}
}

func TestCodexPasskeyAndExpiry(t *testing.T) {
	for _, test := range []string{"unapproved", "signed_request_changed", "invalid_signature", "expired_access", "removed", "expired_token"} {
		t.Run(test, func(t *testing.T) {
			f := loginTest(t)
			switch test {
			case "invalid_signature", "unapproved", "signed_request_changed":
				data := f.freshApproval(t)
				if test == "unapproved" {
					if _, err := f.Store.DB.W.Exec("UPDATE web_credentials SET approved=0"); err != nil {
						t.Fatal(err)
					}
				}
				if test == "signed_request_changed" {
					f.query.Set("state", "changed")
					data["request"] = f.query.Encode()
				}
				if test == "invalid_signature" {
					data["signature"] = "bad"
				}
				if w := f.finish(data); w.Code < 400 || w.Code >= 500 {
					t.Fatal("invalid passkey consent accepted")
				}
			default:
				access, refresh := f.tokens(t)
				switch test {
				case "expired_access":
					past := time.Now().Add(-time.Hour)
					if err := f.Store.SetExpiry(t.Context(), f.access.ID, &past); err != nil {
						t.Fatal(err)
					}
				case "removed":
					if err := f.Store.RemoveCredential(t.Context(), f.cred.ID); err != nil {
						t.Fatal(err)
					}
				case "expired_token":
					if _, err := f.Store.DB.W.Exec("UPDATE web_mcp_grants SET expires_at=1"); err != nil {
						t.Fatal(err)
					}
				}
				if f.mcp(access).Code != 401 || f.exchange(url.Values{"client_id": {f.client}, "grant_type": {"refresh_token"}, "refresh_token": {refresh}}).Code != 400 {
					t.Fatal("access survives revocation")
				}
			}
		})
	}
}

func TestCodexSessionIsolationAndCleanup(t *testing.T) {
	f := loginTest(t)
	access, refresh := f.tokens(t)
	ctx := t.Context()
	sessionFromMCP := readJSON(t, f.mcp(access), 200)["serial"].(string)
	other, invite, err := f.Store.Create(ctx, Access{Name: "second", AllBots: true, Role: RoleFull})
	if err != nil {
		t.Fatal(err)
	}
	cred := f.cred
	cred.ID = random(16)
	if _, err := f.Store.Enroll(ctx, invite, other.ID, cred, "code", "other", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.Store.Approve(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
	cookie, err := f.Store.Session(ctx, cred.ID, other.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	ck := CookieName + "=" + cookie
	if m := readJSON(t, request(f.h, "GET", "/web/codex", "", "Cookie", ck), 200); len(m["connections"].([]any)) != 0 {
		t.Fatal("other account sees grant")
	}
	path := "/web/codex/" + strings.TrimPrefix(sessionFromMCP, "codex:") + "/revoke"
	if w := request(f.h, "POST", path, "{}", "Origin", testOrigin, "X-Panel", "1", "Content-Type", "application/json", "Cookie", ck); w.Code != 404 || f.mcp(access).Code != 200 {
		t.Fatal("other account revoked grant")
	}
	if _, err := f.RecheckGrant(ctx, sessionFromMCP, ""); err != nil {
		t.Fatal(err)
	}
	values := url.Values{"token": {refresh}, "client_id": {f.client}}
	if w := request(f.h, "POST", "/oauth/revoke", values.Encode(), "Content-Type", "application/x-www-form-urlencoded"); w.Code != 200 || f.mcp(access).Code != 401 {
		t.Fatal("OAuth revocation failed")
	}
	if _, err := f.RecheckGrant(ctx, sessionFromMCP, ""); err == nil {
		t.Fatal("revoked grant still resolves")
	}

	next := f.grant(t)
	if _, err := f.Store.DB.W.Exec("UPDATE web_mcp_grants SET code_until=1"); err != nil {
		t.Fatal(err)
	}
	if f.exchange(next).Code != 400 {
		t.Fatal("expired code accepted")
	}
	f.Store.Prune(ctx)
	var count int
	if err := f.Store.DB.R.QueryRow("SELECT COUNT(*) FROM web_mcp_grants").Scan(&count); err != nil || count != 0 {
		t.Fatal("stale codes", count, err)
	}
}

func TestCodexConcurrentRefresh(t *testing.T) {
	f := loginTest(t)
	_, refresh := f.tokens(t)
	p := url.Values{"grant_type": {"refresh_token"}, "client_id": {f.client}, "refresh_token": {refresh}}
	replies := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { replies <- f.exchange(p) }()
	}
	a, b := <-replies, <-replies
	if b.Code == 200 {
		a, b = b, a
	}
	if a.Code != 200 || b.Code != 400 {
		t.Fatalf("concurrent status %d/%d", a.Code, b.Code)
	}
	if f.mcp(readJSON(t, a, 200)["access_token"].(string)).Code != 401 {
		t.Fatal("replay did not revoke the family")
	}
}

// Consent given for viewing is a ceiling, including after token refresh.
// A second, signed consent may use the newly granted management role.
func TestCodexViewGrantStaysReadOnly(t *testing.T) {
	f := loginTest(t)
	setRole := func(role string) {
		t.Helper()
		if _, err := f.Store.DB.W.ExecContext(t.Context(), "UPDATE web_access SET role=? WHERE id=?", role, f.access.ID); err != nil {
			t.Fatal(err)
		}
	}
	assertRole := func(token, role string) {
		t.Helper()
		data := readJSON(t, f.mcp(token), 200)
		if data["role"] != role || data["first"] != true || data["second"] != false {
			t.Fatal("unexpected delegated permissions")
		}
	}
	setRole(RoleView)
	access, refresh := f.tokens(t)
	assertRole(access, RoleView)
	setRole(RoleManage)
	assertRole(access, RoleView)
	rotated := readJSON(t, f.exchange(url.Values{"client_id": {f.client}, "grant_type": {"refresh_token"}, "refresh_token": {refresh}}), 200)
	assertRole(rotated["access_token"].(string), RoleView)
	fresh, _ := f.tokens(t)
	assertRole(fresh, RoleManage)
}

// Full access on the web never confers full or owner rights on an OAuth client.
func TestCodexFullRoleKeepsOriginalLimits(t *testing.T) {
	f := loginTest(t)
	set := func(role string) {
		t.Helper()
		if _, err := f.Store.DB.W.ExecContext(t.Context(), "UPDATE web_access SET role=?,all_bots=1,bots='[]' WHERE id=?", role, f.access.ID); err != nil {
			t.Fatal(err)
		}
	}
	assertScope := func(token, role string) {
		t.Helper()
		data := readJSON(t, f.mcp(token), 200)
		if data["role"] != role || data["first"] != true || data["second"] != true {
			t.Fatal("unexpected delegated role or bot set")
		}
	}
	set(RoleView)
	view, _ := f.tokens(t)
	set(RoleManage)
	manager, refresh := f.tokens(t)
	assertScope(view, RoleView)
	assertScope(manager, RoleManage)
	set(RoleFull)
	assertScope(view, RoleView)
	assertScope(manager, RoleManage)
	renewed := readJSON(t, f.exchange(url.Values{"client_id": {f.client}, "grant_type": {"refresh_token"}, "refresh_token": {refresh}}), 200)
	assertScope(renewed["access_token"].(string), RoleManage)
	fresh, _ := f.tokens(t)
	assertScope(fresh, RoleManage)
}
