package webaccess

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ownerFixture(t *testing.T) *loginFixture {
	t.Helper()
	f := loginTest(t)
	f.Register(f.API.Mux)
	if _, err := f.Store.DB.W.Exec("UPDATE web_access SET role='full',all_bots=1,bots='[]' WHERE id=?", f.access.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *loginFixture) setPhoneOwner(t *testing.T, on bool) {
	t.Helper()
	q := "DELETE FROM web_owner_grants WHERE credential_id=? AND access_id=?"
	if on {
		q = "INSERT INTO web_owner_grants(credential_id,access_id,granted_at) VALUES(?,?,unixepoch())"
	}
	if _, err := f.Store.DB.W.Exec(q, f.cred.ID, f.access.ID); err != nil {
		t.Fatal(err)
	}
}

func (f *loginFixture) webSignIn(t *testing.T, flags byte) *httptest.ResponseRecorder {
	t.Helper()
	headers := []string{"Origin", testOrigin, "X-Panel", "1", "Content-Type", "application/json"}
	opts := readJSON(t, request(f.h, "POST", "/web/login/begin", "{}", headers...), 200)
	pk := opts["public_key"].(map[string]any)
	if pk["userVerification"] != "required" {
		t.Fatal("user verification not required")
	}
	cd, _ := json.Marshal(map[string]any{"type": "webauthn.get", "origin": testOrigin, "challenge": pk["challenge"]})
	ad := append(hash("panel.example"), flags, 0, 0, 0, 0)
	digest := sha256.Sum256(append(ad, hash(string(cd))...))
	sig, err := ecdsa.SignASN1(rand.Reader, f.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"challenge_id": opts["challenge_id"], "id": b64.EncodeToString(f.cred.ID), "client_data_json": b64.EncodeToString(cd), "authenticator_data": b64.EncodeToString(ad), "signature": b64.EncodeToString(sig)})
	return request(f.h, "POST", "/web/login/finish", string(raw), headers...)
}

func (f *loginFixture) ownerCookie(t *testing.T) string {
	t.Helper()
	w := f.webSignIn(t, 5)
	cookie, _, ok := strings.Cut(w.Header().Get("Set-Cookie"), ";")
	if w.Code != 204 || !ok || !strings.HasPrefix(cookie, CookieName+"=") {
		t.Fatalf("login status %d", w.Code)
	}
	return cookie
}

func (f *loginFixture) expectOwner(t *testing.T, ck string, want bool) {
	t.Helper()
	p := readJSON(t, request(f.h, "GET", "/api/ping", "", "Cookie", ck), 200)
	if p["kind"] != "web" || p["source"] != "web" || (p["owner"] == true) != want {
		t.Errorf("want web owner=%v, got %v (kind %v)", want, p["owner"], p["kind"])
	}
	w := request(f.h, "GET", "/api/access", "", "Cookie", ck, "X-Panel-Source", "ui")
	if want && w.Code != 200 || !want && w.Code != 403 {
		t.Errorf("owner=%v, access returned %d", want, w.Code)
	}
}

func TestWebOwnerFreshLogin(t *testing.T) {
	f := ownerFixture(t)
	old, second := f.ownerCookie(t), f.ownerCookie(t)
	f.expectOwner(t, old, false)
	f.setPhoneOwner(t, true)
	f.expectOwner(t, old, false)
	f.expectOwner(t, second, false)
	token, err := f.Store.Session(t.Context(), f.cred.ID, f.access.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	f.expectOwner(t, CookieName+"="+token, false)
	signed := f.ownerCookie(t)
	f.expectOwner(t, signed, true)
	f.expectOwner(t, second, false)
	if w := request(f.h, "POST", "/api/access", "{}", "Cookie", signed, "Origin", "https://unrelated.example", "Content-Type", "application/json", "X-Panel", "1"); w.Code != 403 {
		t.Fatal("foreign origin accepted")
	}
	if w := request(f.h, "GET", "/mcp", "", "Cookie", signed); w.Code != 404 {
		t.Fatal("legacy transport exposed")
	}
	f.setPhoneOwner(t, false)
	f.expectOwner(t, signed, false)
	f.setPhoneOwner(t, true)
	f.expectOwner(t, signed, false)
	f.expectOwner(t, f.ownerCookie(t), true)
}

func TestWebOwnerIsOneCredential(t *testing.T) {
	f := ownerFixture(t)
	f.setPhoneOwner(t, true)
	f.expectOwner(t, f.ownerCookie(t), true)
	other := *f
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other.key = key
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	other.cred = Credential{ID: random(16), PublicKey: pub, Alg: algES256}
	invite, err := f.Store.Invite(t.Context(), f.access.ID)
	if err != nil {
		t.Fatal(err)
	}
	poll, err := f.Store.Enroll(t.Context(), invite, f.access.ID, other.cred, "code", "device", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Store.Approve(t.Context(), other.cred.ID); err != nil {
		t.Fatal(err)
	}
	other.expectOwner(t, other.ownerCookie(t), false)
	other.setPhoneOwner(t, true)
	wait := request(f.h, "GET", "/web/pending/"+poll, "")
	ck, _, ok := strings.Cut(wait.Header().Get("Set-Cookie"), ";")
	if wait.Code != 200 || !ok {
		t.Fatal("missing enrollment session")
	}
	other.expectOwner(t, ck, false)
	other.expectOwner(t, other.ownerCookie(t), true)
	if w := other.webSignIn(t, 1); w.Code != 401 || w.Header().Get("Set-Cookie") != "" {
		t.Fatal("unverified assertion admitted")
	}
}

func TestWebOwnerNotDelegatedToCodex(t *testing.T) {
	f := ownerFixture(t)
	f.setPhoneOwner(t, true)
	ck := f.ownerCookie(t)
	f.expectOwner(t, ck, true)
	bearer, _ := f.tokens(t)
	m := readJSON(t, f.mcp(bearer), 200)
	if m["role"] != "manage" {
		t.Fatal("unexpected delegated role")
	}
	c, err := f.RecheckGrant(t.Context(), m["serial"].(string), "")
	if err != nil || c.IsOwner() || c.Scope == nil || c.Scope.Role != "manage" {
		t.Fatal("raw delegation retained ownership")
	}
	if w := request(f.h, "GET", "/api/access", "", "Authorization", "Bearer "+bearer); w.Code != 401 {
		t.Fatal("bearer accepted as owner")
	}
	f.expectOwner(t, ck, true)
}

func TestWebOwnerSessionEnds(t *testing.T) {
	f := ownerFixture(t)
	f.setPhoneOwner(t, true)
	ck := f.ownerCookie(t)
	f.expectOwner(t, ck, true)
	if w := request(f.h, "POST", "/web/logout", "{}", "Cookie", ck, "Origin", testOrigin, "Content-Type", "application/json", "X-Panel", "1"); w.Code != 204 {
		t.Fatal("logout failed")
	}
	var n int
	if err := f.Store.DB.R.QueryRow("SELECT count(*) FROM web_owner_sessions").Scan(&n); err != nil || n != 0 {
		t.Fatal("owner marker survived logout")
	}
	if w := request(f.h, "GET", "/api/access", "", "Cookie", ck); w.Code != 401 {
		t.Fatal("logged out credential accepted")
	}
	active := f.ownerCookie(t)
	if _, err := f.Store.DB.W.Exec("UPDATE web_access SET role='manage'"); err != nil {
		t.Fatal(err)
	}
	f.expectOwner(t, active, false)
	if _, err := f.Store.DB.W.Exec("UPDATE web_access SET role='full'"); err != nil {
		t.Fatal(err)
	}
	f.expectOwner(t, active, false)
	f.expectOwner(t, f.ownerCookie(t), false)
	f.setPhoneOwner(t, true)
	active = f.ownerCookie(t)
	if err := f.Store.RemoveCredential(t.Context(), f.cred.ID); err != nil {
		t.Fatal(err)
	}
	if w := request(f.h, "GET", "/api/access", "", "Cookie", active); w.Code != 401 {
		t.Fatal("removed key accepted")
	}
}

func TestWebOwnerTermAndKeyChanges(t *testing.T) {
	f := ownerFixture(t)
	f.setPhoneOwner(t, true)
	ck := f.ownerCookie(t)
	set := func(term *time.Time) {
		t.Helper()
		if err := f.Store.SetExpiry(t.Context(), f.access.ID, term); err != nil {
			t.Fatal(err)
		}
	}
	set(nil)
	f.expectOwner(t, ck, true)
	set(Until(1))
	f.expectOwner(t, ck, false)
	set(nil)
	f.expectOwner(t, f.ownerCookie(t), false)
	f.setPhoneOwner(t, true)
	ck = f.ownerCookie(t)
	past := time.Now().Add(-time.Hour)
	set(&past)
	if w := request(f.h, "GET", "/api/access", "", "Cookie", ck); w.Code != 401 {
		t.Fatal("expired owner admitted")
	}
	set(nil)
	f.expectOwner(t, f.ownerCookie(t), false)
	f.setPhoneOwner(t, true)
	ck = f.ownerCookie(t)
	if _, err := f.Store.DB.W.Exec("UPDATE web_credentials SET public_key=? WHERE id=?", random(32), f.cred.ID); err != nil {
		t.Fatal(err)
	}
	f.expectOwner(t, ck, false)
}
