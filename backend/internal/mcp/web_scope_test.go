package mcp

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
	"github.com/SnimanOff/UTBPanel/backend/internal/bots"
	"github.com/SnimanOff/UTBPanel/backend/internal/pki"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func scopedCaller(role string) api.Caller {
	return api.Caller{Identity: pki.Identity{Kind: "web", Serial: "codex:unit", Name: "web:sample"}, Source: api.SourceMCP,
		Scope: &api.Scope{Role: role, Bots: map[int64]bool{22: true, 33: true, 55: true}}}
}

func scopedService(t *testing.T) (*Service, *atomic.Int32) {
	t.Helper()
	db := levelsDB(t, t.Context())
	mux := api.NewMux()
	count := new(atomic.Int32)
	for _, path := range []string{"POST /api/bots/{id}/stop", "POST /api/bots/{id}/restart"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { count.Add(1); w.WriteHeader(204) })
	}
	s, err := New(mux, nil, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	s.Groups = &bots.Groups{DB: db}
	s.DB = db
	s.RecheckGrant = func(context.Context, string, string) (api.Caller, error) { return scopedCaller("manage"), nil }
	s.TestBotParents = func(context.Context) (map[int64]int64, error) { return map[int64]int64{55: 11}, nil }
	s.TrialTargets = func(context.Context, int64) (int64, int64, error) { return 66, 66, nil }
	return s, count
}

func TestWebScopeAndGroupIntersection(t *testing.T) {
	s, _ := scopedService(t)
	for _, test := range []struct {
		role, name string
		bot        int64
		want       bool
	}{
		{"view", "list_bots", 0, true}, {"view", "ping", 0, true}, {"view", "get_bot", 22, true},
		{"view", "restart", 22, false}, {"view", "stop", 22, false}, {"manage", "restart", 22, true},
		{"manage", "stop", 22, true}, {"manage", "get_bot", 11, false}, {"manage", "get_bot", 33, false},
		{"manage", "get_bot", 55, false}, {"manage", "get_audit", 0, false}, {"manage", "list_groups", 0, false},
		{"manage", "start_trial", 22, false}, {"manage", "stop_trial", 22, false},
		{"full", "create_bot", 0, false}, {"unknown", "get_bot", 22, false},
	} {
		c := scopedCaller(test.role)
		args := map[string]any{"id": test.bot, "body": map[string]any{"group_id": 2}}
		err := s.authorize(api.WithCaller(t.Context(), c), s.ops[test.name], args)
		if (err == nil) != test.want {
			t.Errorf("%s %s(%d), allowed=%t, want %t", test.role, test.name, test.bot, err == nil, test.want)
		}
	}
	c := scopedCaller("manage")
	c.Scope = nil
	if err := s.authorize(api.WithCaller(t.Context(), c), s.ops["get_bot"], map[string]any{"id": 22}); err == nil {
		t.Error("a web caller with no scope must fail closed")
	}
	c = scopedCaller("manage")
	s.Groups = nil
	if err := s.authorize(api.WithCaller(t.Context(), c), s.ops["get_bot"], map[string]any{"id": 22}); err == nil {
		t.Error("a missing group policy must fail closed")
	}
}

func TestWebScopeFiltersListsAndTrials(t *testing.T) {
	s, _ := scopedService(t)
	ctx := api.WithCaller(t.Context(), scopedCaller("manage"))
	for _, test := range []struct{ name, in string }{
		{"list_bots", `[{"id":22,"name":"shown"},{"id":11,"name":"hidden"},{"id":55,"name":"hidden"},{"id":33,"name":"hidden"}]`},
		{"get_trial", `{"name":"shown","test_bot":{"id":11,"name":"hidden"},"trial":{"test_bot_id":11,"name":"hidden"},"test_bot_status":"hidden"}`},
		{"ping", `{"name":"shown","scope":{"bots":[22,33,55],"other":"hidden"}}`},
	} {
		var v any
		if err := json.Unmarshal([]byte(test.in), &v); err != nil {
			t.Fatal(err)
		}
		result, err := s.filter(ctx, s.ops[test.name], v)
		raw, _ := json.Marshal(result)
		if err != nil || strings.Contains(string(raw), "hidden") || !strings.Contains(string(raw), "shown") {
			t.Errorf("%s %s %v", test.name, raw, err)
		}
	}
}

func closeWebSession(t *testing.T, session *sdk.ClientSession) {
	t.Helper()
	if err := session.Close(); err != nil {
		t.Error(err)
	}
}

func TestWebCatalogByRole(t *testing.T) {
	s, _ := scopedService(t)
	for _, role := range []string{"view", "manage"} {
		t.Run(role, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				s.ServeHTTP(w, r.WithContext(api.WithCaller(r.Context(), scopedCaller(role))))
			}))
			defer server.Close()
			ctx := t.Context()
			client := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
			session, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: server.URL + "/codex/mcp"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer closeWebSession(t, session)
			listed, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			names := map[string]bool{}
			for _, tool := range listed.Tools {
				names[tool.Name] = true
			}
			for name, want := range map[string]bool{"list_bots": true, "get_logs": true, "get_audit": false, "create_bot": false, "get_server_metrics": false, "stop": role == "manage", "restart": role == "manage", "deploy_release": role == "manage", "wait_action": role == "manage"} {
				if names[name] != want {
					t.Errorf("%s listed=%t, want %t", name, names[name], want)
				}
			}
		})
	}
}

func TestWebApprovalRequiresLiveGrant(t *testing.T) {
	s, n := scopedService(t)
	ctx := api.WithCaller(t.Context(), scopedCaller("manage"))
	r := s.call(ctx, s.ops["stop"], json.RawMessage(`{"id":22}`))
	data, _ := r.StructuredContent.(map[string]any)
	if r.IsError || data["status"] != "pending" || n.Load() != 0 {
		t.Fatal("stop must first go to the owner", data)
	}
	// A restarted panel without the web integration cannot verify the saved grant.
	s.RecheckGrant = nil
	a, err := s.Decide(t.Context(), data["id"].(string), true, "owner")
	if err != nil || a.State != "failed" || n.Load() != 0 {
		t.Fatalf("unverified confirmation: state=%s writes=%d %v", a.State, n.Load(), err)
	}
}

func TestWebWaitCannotOutliveScope(t *testing.T) {
	s, _ := scopedService(t)
	c := scopedCaller("manage")
	ctx := api.WithCaller(t.Context(), c)
	r := s.call(ctx, s.ops["stop"], json.RawMessage(`{"id":22}`))
	data, _ := r.StructuredContent.(map[string]any)
	if r.IsError || data["status"] != "pending" {
		t.Fatal("missing confirmation")
	}
	raw, _ := json.Marshal(map[string]any{"id": data["id"], "timeout": 0})
	s.RecheckGrant = func(context.Context, string, string) (api.Caller, error) { return c, nil }
	if r := s.wait(ctx, raw); r.IsError {
		t.Fatal("own pending action should be visible")
	}
	delete(c.Scope.Bots, 22)
	if result := s.wait(ctx, raw); !result.IsError {
		t.Error("a removed bot is still visible through wait_action")
	}
	c.Scope.Bots[22] = true
	if _, err := s.DB.W.Exec("UPDATE groups SET mcp_mode='off' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if result := s.wait(ctx, raw); !result.IsError {
		t.Error("a hidden group is still visible through wait_action")
	}
}

func TestWebOwnerRechecksCurrentRoleAndBot(t *testing.T) {
	for _, name := range []string{"same", "view", "removed", "revoked", "different", "off"} {
		t.Run(name, func(t *testing.T) {
			s, n := scopedService(t)
			c := scopedCaller("manage")
			r := s.call(api.WithCaller(t.Context(), c), s.ops["stop"], json.RawMessage(`{"id":22}`))
			data, _ := r.StructuredContent.(map[string]any)
			if r.IsError || data["status"] != "pending" || n.Load() != 0 {
				t.Fatal("pending expected")
			}
			switch name {
			case "view":
				c.Scope.Role = "view"
			case "removed":
				delete(c.Scope.Bots, 22)
			case "different":
				c.Serial = "codex:other"
			case "off":
				if _, err := s.DB.W.Exec("UPDATE groups SET mcp_mode='off' WHERE id=2"); err != nil {
					t.Fatal(err)
				}
			}
			s.RecheckGrant = func(context.Context, string, string) (api.Caller, error) {
				if name == "revoked" {
					return api.Caller{}, context.Canceled
				}
				return c, nil
			}
			a, err := s.Decide(t.Context(), data["id"].(string), true, "owner")
			want := "failed"
			var writes int32
			if name == "same" {
				want = "done"
				writes = 1
			}
			if err != nil || a.State != want || n.Load() != writes {
				t.Fatalf("state=%s writes=%d %v", a.State, n.Load(), err)
			}
		})
	}
}

func TestWebSDKCommandsUnderPolicy(t *testing.T) {
	s, n := scopedService(t)
	ctx := t.Context()
	identity := scopedCaller("manage")
	s.RecheckGrant = func(context.Context, string, string) (api.Caller, error) { return identity, nil }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r.WithContext(api.WithCaller(r.Context(), identity)))
	}))
	defer server.Close()
	client := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: server.URL + "/codex/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWebSession(t, session)
	call := func(name string, args map[string]any, denied bool) map[string]any {
		t.Helper()
		r, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if r.IsError != denied {
			t.Fatalf("%s denied=%t", name, r.IsError)
		}
		m, _ := r.StructuredContent.(map[string]any)
		return m
	}
	for _, bot := range []int{11, 33, 55} {
		call("restart", map[string]any{"id": bot}, true)
	}
	if n.Load() != 0 {
		t.Fatal("modified an inaccessible bot")
	}
	call("restart", map[string]any{"id": 22}, false)
	if n.Load() != 1 {
		t.Fatal("did not restart the authorized bot")
	}
	stop := call("stop", map[string]any{"id": 22}, false)
	if stop["status"] != "pending" || n.Load() != 1 {
		t.Fatal("stop bypassed owner approval")
	}
	id := stop["id"].(string)
	result, err := s.Decide(ctx, id, true, "fixture-owner")
	if err != nil || result.State != "done" || n.Load() != 2 {
		t.Fatal("owner confirmation not applied once", err)
	}
	wait := map[string]any{"id": id, "timeout": 0}
	if call("wait_action", wait, false)["status"] != "done" {
		t.Fatal("no outcome")
	}
	for _, mode := range []string{"read", "off"} {
		if _, err = s.DB.W.Exec("UPDATE groups SET mcp_mode=? WHERE id=2", mode); err != nil {
			t.Fatal(err)
		}
		call("restart", map[string]any{"id": 22}, true)
		call("wait_action", wait, mode == "off")
	}
	if n.Load() != 2 {
		t.Fatal("executed after policy changed")
	}
}

func TestWebCommandRechecksAfterQueue(t *testing.T) {
	for _, mode := range []string{"valid", "revoked", "view", "lost_bot", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			s, n := scopedService(t)
			original := scopedCaller("manage")
			live := scopedCaller("manage")
			switch mode {
			case "view":
				live.Scope.Role = "view"
			case "lost_bot":
				delete(live.Scope.Bots, 22)
			}
			if mode != "disabled" {
				s.RecheckGrant = func(ctx context.Context, serial, ip string) (api.Caller, error) {
					if ctx.Value(&s.Groups.Guard) != true {
						t.Error("grant checked before acquiring group lock")
					}
					if mode == "revoked" {
						return api.Caller{}, context.Canceled
					}
					return live, nil
				}
			} else {
				s.RecheckGrant = nil
			}
			// The authenticated HTTP request carries a snapshot. While it waited for
			// the group lock the underlying grant may have changed.
			result := s.call(api.WithCaller(t.Context(), original), s.ops["restart"], json.RawMessage(`{"id":22}`))
			if mode == "valid" {
				if result.IsError || n.Load() != 1 {
					t.Fatal("valid restart denied")
				}
			} else if !result.IsError || n.Load() != 0 {
				t.Fatal("stale authorization reached the bot")
			}
		})
	}
}
