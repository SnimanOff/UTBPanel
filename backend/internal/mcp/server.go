// Package mcp exposes the OpenAPI operation catalog over Streamable HTTP.
package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	spec "github.com/SnimanOff/UTBPanel/backend/api"
	"github.com/SnimanOff/UTBPanel/backend/internal/alerts"
	"github.com/SnimanOff/UTBPanel/backend/internal/api"
	"github.com/SnimanOff/UTBPanel/backend/internal/audit"
	"github.com/SnimanOff/UTBPanel/backend/internal/bots"
	"github.com/SnimanOff/UTBPanel/backend/internal/secretreq"
	"github.com/SnimanOff/UTBPanel/backend/internal/store"
	"github.com/SnimanOff/UTBPanel/backend/internal/webaccess"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type Service struct {
	API    http.Handler
	Audit  *audit.Log
	Groups *bots.Groups
	// TestBotParents returns the core's test-bot to primary-bot mapping.
	TestBotParents func(context.Context) (map[int64]int64, error)
	// TrialTargets returns the attached test bot and the active trial's bot.
	TrialTargets func(context.Context, int64) (attached, active int64, err error)
	// DB keeps pending actions; without it confirm-level calls are refused.
	DB      *store.DB
	Notes   *alerts.Service
	Secrets *secretreq.Store
	// RecheckGrant resolves an unexpired, unrevoked web grant before a deferred operation.
	RecheckGrant func(context.Context, string, string) (api.Caller, error)
	handler      http.Handler
	ops          map[string]operation

	mu      sync.Mutex
	changed chan struct{}
}

func New(handler http.Handler, auditLog *audit.Log, log *slog.Logger) (*Service, error) {
	ops, err := operations()
	if err != nil {
		return nil, err
	}
	s := &Service{API: handler, Audit: auditLog, ops: map[string]operation{}}
	for _, op := range ops {
		s.ops[op.ID] = op
	}
	// A stateless handler selects the catalog from the authenticated request,
	// never from a session identifier or client-provided role.
	catalog := func(role string) *sdk.Server {
		server := sdk.NewServer(&sdk.Implementation{Name: "utbpanel", Version: "1"}, &sdk.ServerOptions{Logger: log})
		if role != webaccess.RoleView {
			server.AddTool(waitTool(), func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return s.wait(ctx, req.Params.Arguments), nil
			})
		}
		for _, op := range ops {
			if role != "" && !webTool(role, op) {
				continue
			}
			description := op.Summary
			if op.Untrusted {
				description += UntrustedNote
			}
			server.AddTool(&sdk.Tool{Name: op.ID, Description: description, InputSchema: op.Schema, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: op.MCP == spec.Read}}, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return s.call(ctx, op, req.Params.Arguments), nil
			})
		}
		return server
	}
	device := catalog("")
	view := sync.OnceValue(func() *sdk.Server { return catalog(webaccess.RoleView) })
	manage := sync.OnceValue(func() *sdk.Server { return catalog(webaccess.RoleManage) })
	s.handler = sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		c := api.CallerFrom(r.Context())
		if !webCaller(c) {
			return device
		}
		if c.Scope.Role == webaccess.RoleView {
			return view()
		}
		return manage()
	}, &sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: log, MaxRequestBodyBytes: 4 << 20, PropagateRequestCancellation: true})
	return s, nil
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	caller := api.CallerFrom(r.Context())
	if caller.Source != api.SourceMCP || caller.Serial == "" {
		api.WriteError(w, http.StatusForbidden, "mcp_token_required", "используйте токен MCP из меню gate")
		return
	}
	if webCaller(caller) && (!validWebScope(caller) || s.Groups == nil) {
		api.WriteError(w, http.StatusForbidden, "invalid_scope", "нет действующего доступа к ботам")
		return
	}
	// Individual calls use the API audit; protocol initialization/polling does
	// not create indistinguishable POST /mcp entries.
	audit.Skip(r)
	s.handler.ServeHTTP(w, r)
}

func toolError(message string) *sdk.CallToolResult {
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: message}}}
}
func (s *Service) denied(ctx context.Context, op operation, args map[string]any, message string) *sdk.CallToolResult {
	if s.Audit != nil {
		caller := api.CallerFrom(ctx)
		var bot int64
		if strings.HasPrefix(op.Path, "/api/bots/{id}") {
			bot, _ = strconv.ParseInt(fmt.Sprint(args["id"]), 10, 64)
		}
		code, _, _ := strings.Cut(message, ":")
		s.Audit.Write(context.WithoutCancel(ctx), audit.Entry{Key: caller.Name, IP: caller.IP, Source: string(api.SourceMCP), Action: "mcp." + op.ID, BotID: bot, Result: code})
	}
	return toolError(message)
}

func (s *Service) call(ctx context.Context, op operation, raw json.RawMessage) *sdk.CallToolResult {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var args map[string]any
	if err := dec.Decode(&args); err != nil || args == nil {
		return s.denied(ctx, op, nil, "invalid_arguments: expected an object")
	}
	validation, err := validationValue(args)
	if err != nil {
		return s.denied(ctx, op, args, "invalid_arguments: number is out of range")
	}
	if err := op.Validator.Validate(validation); err != nil {
		return s.denied(ctx, op, args, "invalid_arguments: "+err.Error())
	}
	caller := api.CallerFrom(ctx)
	if caller.Source != api.SourceMCP || caller.Serial == "" {
		return s.denied(ctx, op, args, "forbidden: device identity is required")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if s.Groups != nil {
		var unlock func()
		var err error
		ctx, unlock, err = s.Groups.Guard.Lock(ctx)
		if err != nil {
			return s.denied(ctx, op, args, "unavailable: permission check timed out")
		}
		defer unlock()
	}
	// A call may have waited for a prior command. Refresh after taking the
	// group lock so a stale HTTP identity cannot start a new operation.
	if webCaller(caller) {
		current, ok := s.liveWebCaller(ctx, caller)
		if !ok {
			return s.denied(ctx, op, args, "forbidden: web authorization ended")
		}
		ctx = api.WithCaller(ctx, current)
	}
	if err := s.authorize(ctx, op, args); err != nil {
		return s.denied(ctx, op, args, err.Error())
	}
	if op.MCP == spec.Confirm {
		return s.request(ctx, op, args)
	}
	if op.ID == "create_bot" {
		return s.askToken(ctx, op, args)
	}
	return s.execute(ctx, op, args)
}

// execute performs an authorized operation as the caller in ctx.
func (s *Service) execute(ctx context.Context, op operation, args map[string]any) *sdk.CallToolResult {
	caller := api.CallerFrom(ctx)
	path := op.Path
	query := url.Values{}
	for _, p := range op.Parameters {
		value, ok := args[p.Name]
		if !ok {
			continue
		}
		text := fmt.Sprint(value)
		if p.In == "path" {
			if text == "" || text == "." || text == ".." || strings.ContainsAny(text, "/\\\x00") {
				return s.denied(ctx, op, args, "invalid_arguments: invalid path parameter")
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(text))
		} else {
			query.Set(p.Name, text)
		}
	}
	var body io.Reader
	contentType := "application/json"
	if value, ok := args["body"]; ok {
		if op.MediaType == "multipart/form-data" {
			fields, ok := value.(map[string]any)
			if !ok {
				return s.denied(ctx, op, args, "invalid_arguments: expected form fields")
			}
			var form bytes.Buffer
			writer := multipart.NewWriter(&form)
			for name, value := range fields {
				text, ok := value.(string)
				if !ok {
					return s.denied(ctx, op, args, "invalid_arguments: form fields must be strings")
				}
				if name == "file" {
					data, err := base64.StdEncoding.DecodeString(text)
					if err != nil {
						return s.denied(ctx, op, args, "invalid_arguments: file must be base64")
					}
					part, err := writer.CreateFormFile(name, "bot")
					if err != nil {
						return toolError("invalid_arguments")
					}
					if _, err := part.Write(data); err != nil {
						return toolError("invalid_arguments")
					}
				} else if err := writer.WriteField(name, text); err != nil {
					return toolError("invalid_arguments")
				}
			}
			if err := writer.Close(); err != nil {
				return toolError("invalid_arguments")
			}
			contentType = writer.FormDataContentType()
			body = &form
		} else {
			data, err := json.Marshal(value)
			if err != nil {
				return s.denied(ctx, op, args, "invalid_arguments: invalid body")
			}
			body = bytes.NewReader(data)
		}
	}
	status, value, err := s.internal(ctx, op.Method, path, query, contentType, body, caller.IP)
	if err != nil {
		return toolError(err.Error())
	}
	structured := map[string]any{"result": value}
	value, err = s.filter(ctx, op, value)
	if err != nil {
		return s.denied(ctx, op, args, "unavailable: permissions could not be checked")
	}
	if status < 400 {
		value = op.defs.mark(value, op.Response, 0)
	}
	structured["result"] = value
	text, err := json.Marshal(structured)
	if err != nil {
		return toolError("invalid_response")
	}
	return &sdk.CallToolResult{IsError: status >= 400, StructuredContent: structured, Content: []sdk.Content{&sdk.TextContent{Text: string(text)}}}
}

// internal sends one request to the panel API and decodes its JSON answer.
func (s *Service) internal(ctx context.Context, method, path string, query url.Values, contentType string, body io.Reader, ip string) (int, any, error) {
	r, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:47100"+path, body)
	if err != nil {
		return 0, nil, errors.New("invalid_arguments: invalid request")
	}
	r.URL.RawQuery = query.Encode()
	r.Header.Set("X-Panel", "1")
	r.Header.Set("Content-Type", contentType)
	r.RemoteAddr = netAddress(ip)
	response := &responseBuffer{header: make(http.Header)}
	s.API.ServeHTTP(response, r)
	if response.err != nil {
		return 0, nil, errors.New("response_too_large: narrow the query or request a smaller page")
	}
	if response.status == 0 {
		response.status = http.StatusOK
	}
	var value any = map[string]string{"status": "ok"}
	if response.body.Len() > 0 {
		decoder := json.NewDecoder(&response.body)
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return 0, nil, errors.New("invalid_response: the API did not return JSON")
		}
	}
	return response.status, value, nil
}

// Keep json.Number for forwarding to the API so int64s never pass through
// float64. The schema library's type checker requires Go numeric values.
func validationValue(value any) (any, error) {
	switch x := value.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, nil
		}
		return x.Float64()
	case map[string]any:
		out := make(map[string]any, len(x))
		for key, value := range x {
			v, err := validationValue(value)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for index, value := range x {
			v, err := validationValue(value)
			if err != nil {
				return nil, err
			}
			out[index] = v
		}
		return out, nil
	default:
		return value, nil
	}
}
func netAddress(ip string) string {
	if ip == "" {
		return "127.0.0.1:0"
	}
	return net.JoinHostPort(ip, "0")
}

const maxResponse = 8 << 20

var errResponseTooLarge = errors.New("MCP response exceeds 8 MiB")

type responseBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
	err    error
}

func (b *responseBuffer) Header() http.Header { return b.header }
func (b *responseBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *responseBuffer) Write(data []byte) (int, error) {
	if b.status == 0 {
		b.status = 200
	}
	if b.err != nil {
		return 0, b.err
	}
	if len(data) > maxResponse-b.body.Len() {
		b.err = errResponseTooLarge
		return 0, b.err
	}
	return b.body.Write(data)
}
