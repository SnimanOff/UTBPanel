package panel

import (
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/SnimanOff/UTBPanel/backend/internal/mcp"
)

func TestPanelCodexWiring(t *testing.T) {
	for _, on := range []bool{false, true} {
		cfg := panelConfig(t.TempDir(), t.TempDir())
		cfg.CodexMCP = on
		cfg.Domain = "panel.example"
		cfg.PublicAddr = cfg.Domain
		p, err := New(t.Context(), cfg, slog.Default())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := p.W.Close(); err != nil {
				t.Error(err)
			}
			if err := p.DB.Close(); err != nil {
				t.Error(err)
			}
		})
		h, _ := p.API.Mux.Handler(httptest.NewRequest("GET", "/mcp", nil))
		svc, ok := h.(*mcp.Service)
		if !ok || svc.Groups != p.Bots.Groups || svc.Audit != p.Audit {
			t.Fatal("MCP is not sharing the panel's group and audit services")
		}
		if (svc.RecheckGrant != nil) != on {
			t.Errorf("Codex enabled=%t, recheck=%t", on, svc.RecheckGrant != nil)
		}
	}
}
