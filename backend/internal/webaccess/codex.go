package webaccess

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

const (
	mcpPath          = "/codex/mcp"
	resourceMetadata = "/.well-known/oauth-protected-resource"
	authMetadata     = "/.well-known/oauth-authorization-server"
)

// Only the native, public authorization-code client is supported. There is
// no outbound discovery, remote redirect, client secret, or device login.
type codexAccess struct {
	*Service
	protected http.Handler
	clients   map[string]registration // guarded by Service.mu, short-lived, no disk writes
}
type registration struct {
	callback string
	expires  time.Time
}

// EnableCodex is called once at startup, before constructing the listener.
func (s *Service) EnableCodex(handler http.Handler) {
	if !s.Enabled() || handler == nil || s.Store == nil {
		return
	}
	c := &codexAccess{Service: s, clients: make(map[string]registration)}
	c.protected = auth.RequireBearerToken(c.verify, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: s.RP.Origin + resourceMetadata + mcpPath, Scopes: []string{"bots"},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := auth.TokenInfoFromContext(r.Context())
		caller := info.Extra["caller"].(api.Caller)
		r = r.Clone(api.WithCaller(r.Context(), caller))
		r.Header.Del("Cookie")
		r.Header.Del("Authorization")
		handler.ServeHTTP(w, r)
	}))
	s.codex = c
}

func (c *codexAccess) verify(ctx context.Context, token string, r *http.Request) (*auth.TokenInfo, error) {
	if len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(token, "utba_") || len(token) > 128 {
		return nil, auth.ErrInvalidToken
	}
	caller, exp, err := c.grant(ctx, "", token, clientIP(r))
	if err != nil {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{Scopes: []string{"bots"}, Expiration: exp, UserID: caller.Serial, Extra: map[string]any{"caller": caller}}, nil
}

func oauthError(w http.ResponseWriter, code string) {
	api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": code})
}

// Reserve these exact paths even when disabled so they never serve the SPA.
// Only the bearer-protected transport and public OAuth endpoints bypass the
// browser cookie middleware. /web/codex always uses the usual CSRF checks.
func (s *Service) codexRequest(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path
	web := p == "/web/codex" || strings.HasPrefix(p, "/web/codex/")
	if !web && p != mcpPath && p != authMetadata && p != resourceMetadata && p != resourceMetadata+mcpPath && !strings.HasPrefix(p, "/oauth/") {
		return false
	}
	c := s.codex
	if c == nil || r.URL.EscapedPath() != p {
		http.NotFound(w, r)
		return true
	}
	origin := s.RP.Origin
	if r.TLS == nil || !strings.EqualFold("https://"+r.Host, origin) {
		api.WriteError(w, 421, "bad_host", "use the configured web origin")
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if o := r.Header.Values("Origin"); len(o) > 1 || (len(o) == 1 && o[0] != origin) {
		api.WriteError(w, 403, "bad_origin", "foreign origin")
		return true
	}
	if web {
		return false
	}
	if r.URL.RawQuery != "" && p != "/oauth/authorize" {
		oauthError(w, "invalid_request")
		return true
	}
	if p == mcpPath {
		if r.Method != http.MethodPost && r.Method != http.MethodGet && r.Method != http.MethodDelete {
			w.WriteHeader(405)
			return true
		}
		c.protected.ServeHTTP(w, r)
		return true
	}
	if r.Method == "POST" && s.limited("oauth:"+clientIP(r)) {
		w.WriteHeader(429)
		return true
	}
	switch r.Method + " " + p {
	case "GET " + resourceMetadata, "GET " + resourceMetadata + mcpPath:
		api.WriteJSON(w, 200, map[string]any{
			"resource": origin + mcpPath, "authorization_servers": []string{origin}, "scopes_supported": []string{"bots"}, "bearer_methods_supported": []string{"header"},
		})
	case "GET " + authMetadata:
		api.WriteJSON(w, 200, map[string]any{
			"issuer": origin, "authorization_endpoint": origin + "/oauth/authorize", "token_endpoint": origin + "/oauth/token",
			"registration_endpoint": origin + "/oauth/register", "revocation_endpoint": origin + "/oauth/revoke",
			"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"token_endpoint_auth_methods_supported": []string{"none"}, "code_challenge_methods_supported": []string{"S256"},
			"scopes_supported": []string{"bots"}, "authorization_response_iss_parameter_supported": true,
		})
	case "POST /oauth/register":
		c.register(w, r)
	case "GET /oauth/authorize":
		if _, ok := c.authorization(r.URL.RawQuery); !ok {
			oauthError(w, "invalid_request")
			return true
		}
		// The static consent route never issues a code. That requires an explicit
		// same-origin POST and a fresh user-verified WebAuthn assertion.
		s.Static.ServeHTTP(w, r)
	case "POST /oauth/token", "POST /oauth/revoke":
		c.exchange(w, r)
	default:
		http.NotFound(w, r)
	}
	return true
}

var callbackPattern = regexp.MustCompile(`^http://(127\.0\.0\.1|\[::1\]):([1-9][0-9]{0,4})/callback(/[A-Za-z0-9_-]{1,96})?$`)

func validCallback(raw string) bool {
	parts := callbackPattern.FindStringSubmatch(raw)
	if parts == nil {
		return false
	}
	n, err := strconv.Atoi(parts[2])
	return err == nil && n >= 1024 && n <= 65535
}

func (c *codexAccess) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Callbacks []string `json:"redirect_uris"`
		Auth      string   `json:"token_endpoint_auth_method"`
		Grants    []string `json:"grant_types"`
		Responses []string `json:"response_types"`
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	if kind != "application/json" || d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || (in.Auth != "" && in.Auth != "none") || len(in.Callbacks) != 1 || !validCallback(in.Callbacks[0]) {
		oauthError(w, "invalid_client_metadata")
		return
	}
	for _, g := range in.Grants {
		if g != "authorization_code" && g != "refresh_token" {
			oauthError(w, "invalid_client_metadata")
			return
		}
	}
	for _, rt := range in.Responses {
		if rt != "code" {
			oauthError(w, "invalid_client_metadata")
			return
		}
	}
	now := time.Now()
	id := b64.EncodeToString(random(24))
	c.mu.Lock()
	for k, r := range c.clients {
		if !r.expires.After(now) {
			delete(c.clients, k)
		}
	}
	if len(c.clients) >= 2048 {
		c.mu.Unlock()
		w.WriteHeader(429)
		return
	}
	c.clients[id] = registration{in.Callbacks[0], now.Add(10 * time.Minute)}
	c.mu.Unlock()
	api.WriteJSON(w, 201, map[string]any{"client_id": id, "redirect_uris": in.Callbacks, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
}

func singleValues(p url.Values) bool {
	for _, values := range p {
		if len(values) != 1 {
			return false
		}
	}
	return true
}

func (c *codexAccess) authorization(raw string) (url.Values, bool) {
	if len(raw) > 8192 {
		return nil, false
	}
	p, err := url.ParseQuery(raw)
	if err != nil || !singleValues(p) || p.Get("response_type") != "code" || p.Get("code_challenge_method") != "S256" ||
		p.Get("state") == "" || len(p.Get("state")) > 1024 || (p.Get("scope") != "" && p.Get("scope") != "bots") || p.Get("resource") != c.RP.Origin+mcpPath {
		return nil, false
	}
	challenge, err := b64.Strict().DecodeString(p.Get("code_challenge"))
	if err != nil || len(challenge) != 32 {
		return nil, false
	}
	c.mu.Lock()
	client, ok := c.clients[p.Get("client_id")]
	c.mu.Unlock()
	if !ok || !client.expires.After(time.Now()) || p.Get("redirect_uri") != client.callback {
		return nil, false
	}
	return p, true
}

func (c *codexAccess) consent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Request     string `json:"request"`
		ChallengeID string `json:"challenge_id"`
		Assertion
	}
	if !decode(w, r, &in) {
		return
	}
	p, ok := c.authorization(in.Request)
	if !ok {
		oauthError(w, "invalid_request")
		return
	}
	redirect := func(k, value string) {
		params := url.Values{k: {value}, "state": {p.Get("state")}, "iss": {c.RP.Origin}}
		api.WriteJSON(w, 200, map[string]string{"redirect": p.Get("redirect_uri") + "?" + params.Encode()})
	}
	key := fmt.Sprintf("codex:%x:", hash(in.Request))
	switch r.URL.Path {
	case "/web/codex/deny":
		redirect("error", "access_denied")
		return
	case "/web/codex/begin":
		id := b64.EncodeToString(random(16))
		chal := c.newChallenge(key + id)
		api.WriteJSON(w, 200, map[string]any{"challenge_id": id, "public_key": map[string]any{"challenge": b64.EncodeToString(chal), "rpId": c.RP.ID, "userVerification": "required", "timeout": 120000}})
		return
	}
	challenge, ok := c.takeChallenge(key + in.ChallengeID)
	if !ok {
		oauthError(w, "invalid_request")
		return
	}
	credID, err := b64.DecodeString(in.ID)
	if err != nil {
		oauthError(w, "invalid_request")
		return
	}
	cred, err := c.Store.credential(r.Context(), credID)
	if err != nil || !cred.Approved {
		api.WriteError(w, 403, "access_denied", "нужен одобренный ключ")
		return
	}
	count, err := c.RP.VerifyAssertion(in.Assertion, challenge, cred.PublicKey, cred.Alg, cred.Count)
	if err != nil {
		api.WriteError(w, 403, "access_denied", "не удалось подтвердить ключ")
		return
	}
	code, err := c.issue(r.Context(), p, cred, count, clientIP(r))
	if err != nil {
		api.WriteError(w, 403, "access_denied", "доступ закончился или не разрешён")
		return
	}
	redirect("code", code)
}
