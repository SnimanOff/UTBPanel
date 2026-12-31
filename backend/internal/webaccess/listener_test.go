package webaccess

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
)

func TestWebListenerKeepsPrivateRoutesClosed(t *testing.T) {
	log := slog.Default()
	s, err := New(nil, "panel.example", "127.0.0.1:443", api.New(nil, nil, log), http.NotFoundHandler(), log)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	for _, tc := range []struct {
		method, path, origin string
		status               int
	}{
		{"GET", "/mcp", "", 404}, {"GET", "/docs/ai.md", "", 404}, {"GET", "/api/bots", "", 401},
		{"POST", "/mcp", "https://panel.example", 404}, {"POST", "/api/bots", "https://other.example", 403},
		{"POST", "/web/login/begin", "https://other.example", 403}, {"POST", "/web/login/begin", "https://panel.example", 200},
		{"GET", "/codex/mcp", "", 404}, {"GET", "/.well-known/oauth-authorization-server", "", 404},
	} {
		r := httptest.NewRequest(tc.method, "https://panel.example"+tc.path, strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer fixture")
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("X-Panel", "1")
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
}
