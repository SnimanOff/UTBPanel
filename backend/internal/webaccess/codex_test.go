package webaccess

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
	"github.com/SnimanOff/UTBPanel/backend/internal/store"
	"github.com/SnimanOff/UTBPanel/backend/internal/store/migrations"
)

const testOrigin = "https://panel.example:9443"
const testCallback = "http://127.0.0.1:51345/callback/aBc123Def456"
const testResource = testOrigin + "/codex/mcp"

func testWeb(t *testing.T) *Service {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "panel.db"), migrations.Panel())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	log := slog.Default()
	s, err := New(&Store{DB: db}, "panel.example", ":9443", api.New(nil, nil, log), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }), log)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func enableWeb(t *testing.T, s *Service, h http.Handler) {
	t.Helper()
	s.EnableCodex(h)
}

func request(h http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	for len(headers) >= 2 {
		r.Header.Add(headers[0], headers[1])
		headers = headers[2:]
	}
	if len(headers) != 0 {
		panic("unpaired header in fixture")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func readJSON(t *testing.T, w *httptest.ResponseRecorder, status int) map[string]any {
	t.Helper()
	if w.Code != status {
		t.Fatalf("expected HTTP %d, got %d", status, w.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCodexDiscoveryAndTransportBoundary(t *testing.T) {
	s := testWeb(t)
	paths := []string{"/codex/mcp", "/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource/codex/mcp", "/oauth/authorize", "/oauth/token"}
	for _, path := range paths {
		if w := request(s.Handler(), "GET", path, ""); w.Code != 404 {
			t.Errorf("%s must be off, got %d", path, w.Code)
		}
	}
	enableWeb(t, s, http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { t.Fatal("unauthorized request reached MCP") }))
	h := s.Handler()
	for _, tc := range []struct {
		path    string
		want    int
		headers []string
	}{
		{"/codex/mcp", 401, nil}, {"/codex/mcp", 401, []string{"Authorization", "Bearer fixture"}},
		{"/codex/mcp", 401, []string{"Cookie", CookieName + "=fixture"}},
		{"/codex/mcp", 403, []string{"Origin", "https://wrong.example"}},
		{"/codex/mcp?access_token=fixture", 400, nil},
		{"/codex/mcp", 403, []string{"Origin", testOrigin, "Origin", "https://wrong.example"}},
		{"/codex/mcp", 401, []string{"Authorization", "Bearer one", "Authorization", "Bearer two"}},
	} {
		w := request(h, "POST", tc.path, "{}", tc.headers...)
		if w.Code != tc.want {
			t.Errorf("%s got %d, want %d", tc.path, w.Code, tc.want)
		}
		if tc.want == 401 && !strings.Contains(w.Header().Get("WWW-Authenticate"), testOrigin+"/.well-known/oauth-protected-resource/codex/mcp") {
			t.Error("missing resource challenge")
		}
	}
	for _, raw := range []string{"http://panel.example:9443/codex/mcp", "https://panel.example:1234/codex/mcp", "https://other.example/codex/mcp"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", raw, nil))
		if w.Code != 421 {
			t.Errorf("insecure or wrong origin accepted: status=%d", w.Code)
		}
	}
	m := readJSON(t, request(h, "GET", "/.well-known/oauth-protected-resource/codex/mcp", ""), 200)
	if m["resource"] != testResource || m["authorization_servers"].([]any)[0] != testOrigin {
		t.Fatal("wrong protected resource")
	}
	d := readJSON(t, request(h, "GET", "/.well-known/oauth-authorization-server", ""), 200)
	if d["issuer"] != testOrigin || d["authorization_endpoint"] != testOrigin+"/oauth/authorize" || d["token_endpoint"] != testOrigin+"/oauth/token" || d["registration_endpoint"] != testOrigin+"/oauth/register" || d["code_challenge_methods_supported"].([]any)[0] != "S256" {
		t.Fatal("incomplete discovery")
	}
}

func registerWeb(t *testing.T, h http.Handler, redirect string) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"client_name": "Codex", "redirect_uris": []string{redirect}, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}})
	w := request(h, "POST", "/oauth/register", string(raw), "Content-Type", "application/json")
	data := readJSON(t, w, 201)
	id, _ := data["client_id"].(string)
	if id == "" || data["client_secret"] != nil || data["token_endpoint_auth_method"] != "none" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("public client registration")
	}
	return id
}

func authorizeParams(client string) url.Values {
	return url.Values{"client_id": {client}, "redirect_uri": {testCallback}, "response_type": {"code"}, "resource": {testResource}, "state": {"fixture-state"}, "code_challenge": {b64.EncodeToString(hash(strings.Repeat("x", 50)))}, "code_challenge_method": {"S256"}, "scope": {"bots"}}
}

func TestCodexLoopbackRegistrationAndPKCE(t *testing.T) {
	s := testWeb(t)
	enableWeb(t, s, http.NotFoundHandler())
	h := s.Handler()
	for _, u := range []string{"https://remote.example/callback", "http://127.0.0.1.evil.example:5000/callback", "http://user@127.0.0.1:5010/callback", "http://127.0.0.1:5010/callback?x=1", "http://127.0.0.1:5000/other", testCallback + "#end", "http://127.0.0.1:5010/callback/../file"} {
		raw, _ := json.Marshal(map[string]any{"redirect_uris": []string{u}})
		if w := request(h, "POST", "/oauth/register", string(raw), "Content-Type", "application/json"); w.Code != 400 {
			t.Errorf("accepted unexpected callback (%d)", w.Code)
		}
	}
	client := registerWeb(t, h, testCallback)
	check := func(p url.Values, want int) {
		t.Helper()
		w := request(h, "GET", "/oauth/authorize?"+p.Encode(), "")
		if w.Code != want || w.Header().Get("Location") != "" {
			t.Errorf("authorization response %d, want %d without redirect", w.Code, want)
		}
	}
	check(authorizeParams(client), 200)
	for k, v := range map[string]string{"code_challenge_method": "plain", "code_challenge": "small", "client_id": "unknown", "redirect_uri": "http://127.0.0.1:1234/callback", "state": "", "scope": "admin", "response_type": "token", "resource": testOrigin + "/api"} {
		p := authorizeParams(client)
		p.Set(k, v)
		check(p, 400)
	}
	p := authorizeParams(client)
	p.Add("redirect_uri", testCallback)
	check(p, 400)
}
