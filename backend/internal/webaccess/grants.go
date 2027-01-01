package webaccess

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/SnimanOff/UTBPanel/backend/internal/api"
	"github.com/SnimanOff/UTBPanel/backend/internal/pki"
)

const (
	codeLifetime   = 90 * time.Second
	bearerLifetime = 15 * time.Minute
)

func delegatedRole(role string) string {
	switch role {
	case RoleFull, RoleManage:
		return RoleManage
	case RoleView:
		return RoleView
	}
	return ""
}

func (c *codexAccess) issue(ctx context.Context, p url.Values, cred stored, count uint32, ip string) (string, error) {
	code := "utbc_" + b64.EncodeToString(random(32))
	now := time.Now()
	err := c.Store.DB.Tx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE web_credentials SET last_used=?, ip=?, sign_count=?
   WHERE id=? AND access_id=? AND approved=1 AND (sign_count<? OR (sign_count=0 AND ?=0))`,
			now.Unix(), ip, count, cred.ID, cred.AccessID, count, count)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return ErrNotFound
		}
		a, err := scanAccess(tx.QueryRowContext(ctx, `SELECT `+accessCols+` FROM web_access WHERE id=?`, cred.AccessID))
		if err != nil || a.ExpiredAt(now) || delegatedRole(a.Role) == "" {
			return ErrAccessEnded
		}
		expires := now.Add(SessionTTL)
		if a.ExpiresAt != nil && a.ExpiresAt.Before(expires) {
			expires = *a.ExpiresAt
		}
		bots, _ := json.Marshal(a.Bots)
		_, err = tx.ExecContext(ctx, `INSERT INTO web_mcp_grants(id,access_id,credential_id,role,all_bots,bots,client_id,resource,redirect_uri,challenge,code_hash,code_until,created_at,expires_at)
   VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, b64.EncodeToString(random(18)), a.ID, cred.ID, delegatedRole(a.Role), a.AllBots, string(bots), p.Get("client_id"), c.RP.Origin+mcpPath, p.Get("redirect_uri"), p.Get("code_challenge"), hash(code), now.Add(codeLifetime).Unix(), now.Unix(), expires.Unix())
		return err
	})
	return code, err
}

var pkceVerifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func (c *codexAccess) exchange(w http.ResponseWriter, r *http.Request) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if kind != "application/x-www-form-urlencoded" || r.ParseForm() != nil || !singleValues(r.PostForm) || len(r.Header.Values("Authorization")) != 0 {
		oauthError(w, "invalid_request")
		return
	}
	p := r.PostForm
	resource := c.RP.Origin + mcpPath
	if p.Get("client_id") == "" || p.Get("client_secret") != "" || (p.Get("scope") != "" && p.Get("scope") != "bots") || (p.Get("resource") != "" && p.Get("resource") != resource) {
		oauthError(w, "invalid_request")
		return
	}
	if r.URL.Path == "/oauth/revoke" {
		if p.Get("token") == "" {
			oauthError(w, "invalid_request")
			return
		}
		v := hash(p.Get("token"))
		if _, err := c.Store.DB.W.ExecContext(r.Context(), `DELETE FROM web_mcp_grants WHERE client_id=? AND resource=? AND (access_hash=? OR refresh_hash=?)`, p.Get("client_id"), resource, v, v); err != nil {
			api.WriteError(w, 503, "unavailable", "повторите позже")
			return
		}
		w.WriteHeader(200)
		return
	}
	refresh := p.Get("grant_type") == "refresh_token"
	switch p.Get("grant_type") {
	case "authorization_code":
		if p.Get("resource") != resource || p.Get("code") == "" || !pkceVerifier.MatchString(p.Get("code_verifier")) {
			oauthError(w, "invalid_grant")
			return
		}
	case "refresh_token":
		if p.Get("refresh_token") == "" {
			oauthError(w, "invalid_grant")
			return
		}
	default:
		oauthError(w, "unsupported_grant_type")
		return
	}
	token, err := c.rotate(r.Context(), p, refresh)
	if errors.Is(err, ErrExpired) || errors.Is(err, sql.ErrNoRows) || (err == nil && token == nil) {
		oauthError(w, "invalid_grant")
		return
	}
	if err != nil {
		api.WriteError(w, 503, "unavailable", "повторите позже")
		return
	}
	api.WriteJSON(w, 200, token)
}

// Authorization codes and refresh tokens are single-use. Replay invalidates
// the whole grant, including the newest access token. A replay must commit
// its deletion, hence a nil response rather than a transaction error.
func (c *codexAccess) rotate(ctx context.Context, p url.Values, refresh bool) (map[string]any, error) {
	var response map[string]any
	err := c.Store.DB.Tx(ctx, func(tx *sql.Tx) error {
		now := time.Now().Unix()
		client := p.Get("client_id")
		resource := c.RP.Origin + mcpPath
		lookup := "g.code_hash=?"
		value := hash(p.Get("code"))
		if refresh {
			value = hash(p.Get("refresh_token"))
			lookup = "g.refresh_hash=?"
			res, err := tx.ExecContext(ctx, `DELETE FROM web_mcp_grants WHERE client_id=? AND resource=? AND id=(SELECT grant_id FROM web_mcp_spent WHERE token_hash=?)`, client, resource, value)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 0 {
				return nil
			}
		}
		var id, challenge, redirect string
		var until, expires int64
		var used bool
		err := tx.QueryRowContext(ctx, `SELECT g.id,g.challenge,g.redirect_uri,g.code_until,g.access_hash IS NOT NULL,MIN(g.expires_at,COALESCE(a.expires_at,g.expires_at))
   FROM web_mcp_grants g JOIN web_credentials k ON k.id=g.credential_id AND k.approved=1 AND k.access_id=g.access_id
   JOIN web_access a ON a.id=g.access_id WHERE g.client_id=? AND g.resource=? AND `+lookup, client, resource, value).
			Scan(&id, &challenge, &redirect, &until, &used, &expires)
		if err != nil {
			return err
		}
		if expires <= now {
			return ErrExpired
		}
		if refresh {
			if _, err = tx.ExecContext(ctx, `INSERT INTO web_mcp_spent(token_hash,grant_id) VALUES(?,?)`, value, id); err != nil {
				return err
			}
		} else {
			actual := b64.EncodeToString(hash(p.Get("code_verifier")))
			if redirect != p.Get("redirect_uri") || subtle.ConstantTimeCompare([]byte(actual), []byte(challenge)) != 1 {
				return ErrExpired
			}
			if used {
				_, err = tx.ExecContext(ctx, `DELETE FROM web_mcp_grants WHERE id=?`, id)
				return err
			}
			if until <= now {
				return ErrExpired
			}
		}
		access := "utba_" + b64.EncodeToString(random(32))
		next := "utbr_" + b64.EncodeToString(random(32))
		end := min(expires, now+int64(bearerLifetime/time.Second))
		_, err = tx.ExecContext(ctx, `UPDATE web_mcp_grants SET access_hash=?,access_until=?,refresh_hash=? WHERE id=?`, hash(access), end, hash(next), id)
		if err != nil {
			return err
		}
		response = map[string]any{"token_type": "Bearer", "access_token": access, "expires_in": end - now, "refresh_token": next, "scope": "bots"}
		return nil
	})
	return response, err
}

// Resolve a token for the HTTP transport or a grant id for an owner's deferred
// confirmation. The latter is internal only and cannot authorize HTTP requests.
func (c *codexAccess) grant(ctx context.Context, id, token, ip string) (api.Caller, time.Time, error) {
	now := time.Now().Unix()
	var live, original Access
	var liveBots, originalBots string
	var until int64
	by := "g.id=?"
	var key any = id
	if token != "" {
		by = "g.access_hash=? AND g.access_until>unixepoch()"
		key = hash(token)
	}
	err := c.Store.DB.R.QueryRowContext(ctx, `SELECT g.id,g.role,g.all_bots,g.bots,g.access_until,a.name,a.role,a.all_bots,a.bots
  FROM web_mcp_grants g JOIN web_credentials k ON k.id=g.credential_id AND k.access_id=g.access_id AND k.approved=1
  JOIN web_access a ON a.id=g.access_id
  WHERE g.resource=? AND g.expires_at>? AND (a.expires_at IS NULL OR a.expires_at>?) AND g.access_hash IS NOT NULL AND `+by,
		c.RP.Origin+mcpPath, now, now, key).Scan(&id, &original.Role, &original.AllBots, &originalBots, &until, &live.Name, &live.Role, &live.AllBots, &liveBots)
	if err != nil || delegatedRole(live.Role) == "" || json.Unmarshal([]byte(liveBots), &live.Bots) != nil || json.Unmarshal([]byte(originalBots), &original.Bots) != nil {
		return api.Caller{}, time.Time{}, ErrAccessEnded
	}
	scope := &api.Scope{Role: original.Role, All: original.AllBots && live.AllBots, Bots: map[int64]bool{}}
	if live.Role == RoleView {
		scope.Role = RoleView
	}
	allowed := map[int64]bool{}
	for _, bot := range original.Bots {
		allowed[bot] = true
	}
	if live.AllBots {
		scope.Bots = allowed
	} else {
		for _, bot := range live.Bots {
			if original.AllBots || allowed[bot] {
				scope.Bots[bot] = true
			}
		}
	}
	return api.Caller{
		Identity: pki.Identity{Kind: KindWeb, Serial: "codex:" + id, Name: "codex:" + live.Name},
		IP:       ip, Source: api.SourceMCP, Scope: scope,
	}, time.Unix(until, 0), nil
}

func (s *Service) RecheckGrant(ctx context.Context, serial, ip string) (api.Caller, error) {
	id, ok := strings.CutPrefix(serial, "codex:")
	if !ok || s.codex == nil {
		return api.Caller{}, ErrAccessEnded
	}
	caller, _, err := s.codex.grant(ctx, id, "", ip)
	return caller, err
}

// Only the account that owns a grant can list or revoke it. The native
// bearer credential is not accepted by these cookie-authenticated routes.
func (c *codexAccess) connections(w http.ResponseWriter, r *http.Request) {
	ck, err := r.Cookie(CookieName)
	if err != nil {
		api.WriteError(w, 401, "login_required", "войдите по passkey")
		return
	}
	a, _, _, err := c.Store.Lookup(r.Context(), ck.Value)
	if err != nil {
		api.WriteError(w, 401, "login_required", "войдите по passkey")
		return
	}
	fail := func() { api.WriteError(w, 503, "unavailable", "повторите позже") }
	if r.Method == "POST" {
		res, err := c.Store.DB.W.ExecContext(r.Context(), `DELETE FROM web_mcp_grants WHERE access_id=? AND id=?`, a.ID, r.PathValue("id"))
		if err != nil {
			fail()
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(204)
		return
	}
	rows, err := c.Store.DB.R.QueryContext(r.Context(), `SELECT id,role,created_at,expires_at FROM web_mcp_grants WHERE access_id=? AND access_hash IS NOT NULL AND expires_at>? ORDER BY created_at DESC`, a.ID, time.Now().Unix())
	if err != nil {
		fail()
		return
	}
	defer func() { _ = rows.Close() }()
	list := []map[string]any{}
	for rows.Next() {
		var id, role string
		var created, expires int64
		if rows.Scan(&id, &role, &created, &expires) != nil {
			fail()
			return
		}
		if a.Role == RoleView {
			role = RoleView
		}
		if a.ExpiresAt != nil {
			expires = min(expires, a.ExpiresAt.Unix())
		}
		list = append(list, map[string]any{"id": id, "role": role, "created_at": time.Unix(created, 0).UTC(), "expires_at": time.Unix(expires, 0).UTC()})
	}
	if rows.Err() != nil {
		fail()
		return
	}
	api.WriteJSON(w, 200, map[string]any{"connections": list})
}
