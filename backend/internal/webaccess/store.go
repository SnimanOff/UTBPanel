package webaccess

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/SnimanOff/UTBPanel/backend/internal/store"
)

// Roles of an access.
const (
	RoleView   = "view"
	RoleManage = "manage"
	RoleFull   = "full" // only with all bots: what a child key can do
)

// Lifetimes.
var (
	InviteTTL  = 24 * time.Hour
	SessionTTL = 12 * time.Hour
	PendingTTL = 24 * time.Hour
)

// Access is a person with passkeys.
type Access struct {
	ID          int64        `json:"id"`
	Name        string       `json:"name"`
	Role        string       `json:"role"`
	AllBots     bool         `json:"all_bots"`
	Bots        []int64      `json:"bots"`
	CreatedAt   time.Time    `json:"created_at"`
	CreatedBy   string       `json:"created_by"`
	Credentials []CredInfo   `json:"credentials"`
	Invite      *InviteState `json:"invite,omitempty"`
	// ExpiresAt ends the access; nil is for good.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Expired is ExpiresAt in the past (for the owner's list).
	Expired bool `json:"expired,omitempty"`
}

// AccessDays are the terms an access can be given for; 0 is for good.
var AccessDays = []int{0, 1, 7, 14, 30}

// ValidDays reports whether days is one of AccessDays.
func ValidDays(days int) bool {
	for _, d := range AccessDays {
		if d == days {
			return true
		}
	}
	return false
}

// Until is the end of an access given for days from now, nil for 0.
func Until(days int) *time.Time {
	if days == 0 {
		return nil
	}
	t := time.Now().Add(time.Duration(days) * 24 * time.Hour).UTC().Truncate(time.Second)
	return &t
}

// ExpiredAt reports whether the access has ended by now.
func (a Access) ExpiredAt(now time.Time) bool {
	return a.ExpiresAt != nil && !now.Before(*a.ExpiresAt)
}

func unixOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

// CredInfo is a passkey as the owner sees it.
type CredInfo struct {
	ID        string     `json:"id"` // base64url
	Code      string     `json:"code"`
	Approved  bool       `json:"approved"`
	Device    string     `json:"device"`
	IP        string     `json:"ip"`
	CreatedAt time.Time  `json:"created_at"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
}

// InviteState tells whether a link is still waiting.
type InviteState struct {
	ExpiresAt time.Time `json:"expires_at"`
}

// Errors.
var (
	ErrNotFound = errors.New("webaccess: not found")
	ErrExpired  = errors.New("webaccess: the link is expired or used")
	// ErrAccessEnded means the term of the access is over.
	ErrAccessEnded = errors.New("webaccess: the access has ended")
)

// Store keeps accesses in panel.db.
type Store struct{ DB *store.DB }

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func hash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Create adds an access and returns it with a fresh invite token.
func (s *Store) Create(ctx context.Context, a Access) (Access, string, error) {
	if a.Bots == nil {
		a.Bots = []int64{}
	}
	bots, _ := json.Marshal(a.Bots)
	now := time.Now()
	var token string
	err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO web_access (name, role, all_bots, bots, created_at, created_by, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			a.Name, a.Role, a.AllBots, string(bots), now.Unix(), a.CreatedBy, unixOrNil(a.ExpiresAt))
		if err != nil {
			return err
		}
		a.ID, _ = res.LastInsertId()
		token, err = s.inviteTx(ctx, tx, a.ID)
		return err
	})
	a.CreatedAt = now.UTC()
	return a, token, err
}

func (s *Store) inviteTx(ctx context.Context, tx *sql.Tx, id int64) (string, error) {
	token := b64.EncodeToString(random(24))
	_, err := tx.ExecContext(ctx, `INSERT INTO web_invites (token_hash, access_id, expires_at) VALUES (?, ?, ?)`,
		hash(token), id, time.Now().Add(InviteTTL).Unix())
	return token, err
}

// SetExpiry changes the end of an access (nil: for good). Sessions of an
// access that ends now stop at once: Lookup checks the term.
func (s *Store) SetExpiry(ctx context.Context, id int64, until *time.Time) error {
	res, err := s.DB.W.ExecContext(ctx, `UPDATE web_access SET expires_at = ? WHERE id = ?`, unixOrNil(until), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Invite issues a new link for an existing access (another phone).
func (s *Store) Invite(ctx context.Context, id int64) (string, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if a.ExpiredAt(time.Now()) {
		return "", ErrAccessEnded
	}
	var token string
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		token, err = s.inviteTx(ctx, tx, id)
		return err
	})
	return token, err
}

func scanAccess(row interface{ Scan(...any) error }, extra ...any) (Access, error) {
	var a Access
	var bots string
	var created int64
	var expires sql.NullInt64
	fields := []any{&a.ID, &a.Name, &a.Role, &a.AllBots, &bots, &created, &a.CreatedBy, &expires}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return a, err
	}
	if expires.Valid {
		t := time.Unix(expires.Int64, 0).UTC()
		a.ExpiresAt = &t
		a.Expired = a.ExpiredAt(time.Now())
	}
	if err := json.Unmarshal([]byte(bots), &a.Bots); err != nil {
		return a, err
	}
	if a.Bots == nil {
		a.Bots = []int64{}
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	return a, nil
}

const accessCols = `id, name, role, all_bots, bots, created_at, created_by, expires_at`

// Get returns one access without its credentials.
func (s *Store) Get(ctx context.Context, id int64) (Access, error) {
	a, err := scanAccess(s.DB.R.QueryRowContext(ctx, `SELECT `+accessCols+` FROM web_access WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// List returns every access with its passkeys and open invites.
func (s *Store) List(ctx context.Context) ([]Access, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT `+accessCols+` FROM web_access ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var out []Access
	for rows.Next() {
		a, err := scanAccess(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		a.Credentials = []CredInfo{}
		out = append(out, a)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		crows, err := s.DB.R.QueryContext(ctx, `SELECT id, code, approved, device, ip, created_at, last_used FROM web_credentials WHERE access_id = ? ORDER BY created_at`, out[i].ID)
		if err != nil {
			return nil, err
		}
		for crows.Next() {
			var c CredInfo
			var id []byte
			var created int64
			var used sql.NullInt64
			if err := crows.Scan(&id, &c.Code, &c.Approved, &c.Device, &c.IP, &created, &used); err != nil {
				_ = crows.Close()
				return nil, err
			}
			c.ID = b64.EncodeToString(id)
			c.CreatedAt = time.Unix(created, 0).UTC()
			if used.Valid {
				t := time.Unix(used.Int64, 0).UTC()
				c.LastUsed = &t
			}
			out[i].Credentials = append(out[i].Credentials, c)
		}
		_ = crows.Close()
		var exp int64
		if s.DB.R.QueryRowContext(ctx, `SELECT MAX(expires_at) FROM web_invites WHERE access_id = ? AND used_at IS NULL AND expires_at > ?`,
			out[i].ID, time.Now().Unix()).Scan(&exp) == nil && exp > 0 {
			out[i].Invite = &InviteState{ExpiresAt: time.Unix(exp, 0).UTC()}
		}
	}
	if out == nil {
		out = []Access{}
	}
	return out, nil
}

// Delete removes an access with its passkeys, invites and sessions.
func (s *Store) Delete(ctx context.Context, id int64) error {
	return s.DB.Tx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM web_sessions WHERE access_id = ?`,
			`DELETE FROM web_credentials WHERE access_id = ?`,
			`DELETE FROM web_invites WHERE access_id = ?`,
			`DELETE FROM web_access WHERE id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// InviteAccess returns the access an unused, unexpired invite leads to.
func (s *Store) InviteAccess(ctx context.Context, token string) (Access, error) {
	var id int64
	err := s.DB.R.QueryRowContext(ctx, `SELECT access_id FROM web_invites WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
		hash(token), time.Now().Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Access{}, ErrExpired
	}
	if err != nil {
		return Access{}, err
	}
	a, err := s.Get(ctx, id)
	if err == nil && a.ExpiredAt(time.Now()) {
		return a, ErrExpired
	}
	return a, err
}

// Enroll spends the invite and stores a passkey waiting for approval. It
// returns the poll token of the waiting page.
func (s *Store) Enroll(ctx context.Context, token string, accessID int64, c Credential, code, device, ip string) (string, error) {
	poll := b64.EncodeToString(random(24))
	err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE web_invites SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
			time.Now().Unix(), hash(token), time.Now().Unix())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrExpired
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO web_credentials (id, access_id, public_key, alg, sign_count, code, poll_hash, device, ip, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, accessID, c.PublicKey, c.Alg, c.Count, code, hash(poll), device, ip, time.Now().Unix())
		return err
	})
	return poll, err
}

// Approve marks a passkey approved.
func (s *Store) Approve(ctx context.Context, credID []byte) error {
	res, err := s.DB.W.ExecContext(ctx, `UPDATE web_credentials SET approved = 1 WHERE id = ?`, credID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RemoveCredential deletes a passkey and its sessions.
func (s *Store) RemoveCredential(ctx context.Context, credID []byte) error {
	return s.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE credential_id = ?`, credID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM web_credentials WHERE id = ?`, credID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// stored is a passkey for sign-in.
type stored struct {
	ID        []byte
	AccessID  int64
	PublicKey []byte
	Alg       int64
	Count     uint32
	Approved  bool
}

func (s *Store) credential(ctx context.Context, id []byte) (stored, error) {
	var c stored
	err := s.DB.R.QueryRowContext(ctx, `SELECT id, access_id, public_key, alg, sign_count, approved FROM web_credentials WHERE id = ?`, id).
		Scan(&c.ID, &c.AccessID, &c.PublicKey, &c.Alg, &c.Count, &c.Approved)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// Poll answers the waiting page: approved (with the credential id),
// waiting, or gone (rejected or expired).
func (s *Store) Poll(ctx context.Context, poll string) (state string, cred stored, err error) {
	err = s.DB.R.QueryRowContext(ctx, `SELECT id, access_id, approved, created_at FROM web_credentials WHERE poll_hash = ?`, hash(poll)).
		Scan(&cred.ID, &cred.AccessID, &cred.Approved, new(int64))
	if errors.Is(err, sql.ErrNoRows) {
		return "gone", cred, nil
	}
	if err != nil {
		return "", cred, err
	}
	if !cred.Approved {
		return "waiting", cred, nil
	}
	// The poll token gives one session, once.
	if _, err := s.DB.W.ExecContext(ctx, `UPDATE web_credentials SET poll_hash = NULL WHERE id = ?`, cred.ID); err != nil {
		return "", cred, err
	}
	return "approved", cred, nil
}

// Session creates an ordinary session, including for a newly enrolled key.
func (s *Store) Session(ctx context.Context, credID []byte, accessID int64, ip string, count uint32) (string, error) {
	return s.newSession(ctx, credID, accessID, ip, count, nil)
}

// Only loginFinish supplies a public key after a fresh verified assertion.
// An existing session, a pending enrollment or an OAuth flow cannot opt in.
func (s *Store) newSession(ctx context.Context, credID []byte, accessID int64, ip string, count uint32, verifiedKey []byte) (string, error) {
	token := b64.EncodeToString(random(32))
	now := time.Now()
	err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO web_sessions (token_hash, credential_id, access_id, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			hash(token), credID, accessID, now.Unix(), now.Add(SessionTTL).Unix()); err != nil {
			return err
		}
		if len(verifiedKey) > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO web_owner_sessions(token_hash,credential_id)
    SELECT ?,c.id FROM web_owner_grants g
    JOIN web_credentials c ON c.id=g.credential_id AND c.access_id=g.access_id
    JOIN web_access a ON a.id=g.access_id
    WHERE c.id=? AND c.access_id=? AND c.public_key=? AND c.approved=1
      AND a.role='full' AND a.all_bots=1 AND (a.expires_at IS NULL OR a.expires_at>unixepoch())`,
				hash(token), credID, accessID, verifiedKey); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE web_credentials SET last_used = ?, ip = ?, sign_count = MAX(sign_count, ?) WHERE id = ?`, now.Unix(), ip, count, credID)
		return err
	})
	return token, err
}

// Lookup reads the credential, role and login-specific owner marker in one
// snapshot. A role or grant read for a different session is never reused.
func (s *Store) Lookup(ctx context.Context, token string) (Access, []byte, bool, error) {
	var cred []byte
	var owner bool
	a, err := scanAccess(s.DB.R.QueryRowContext(ctx, `
  SELECT a.id,a.name,a.role,a.all_bots,a.bots,a.created_at,a.created_by,a.expires_at,c.id,
   EXISTS (SELECT 1 FROM web_owner_sessions os
    JOIN web_owner_grants g ON g.credential_id=os.credential_id
    WHERE os.token_hash=s.token_hash AND os.credential_id=c.id AND g.access_id=a.id)
  FROM web_sessions s
  JOIN web_credentials c ON c.id=s.credential_id AND c.access_id=s.access_id AND c.approved=1
  JOIN web_access a ON a.id=s.access_id
  WHERE s.token_hash=? AND s.expires_at>?`, hash(token), time.Now().Unix()), &cred, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return Access{}, nil, false, ErrNotFound
	}
	if err != nil {
		return Access{}, nil, false, err
	}
	if a.ExpiredAt(time.Now()) {
		s.EndSession(ctx, token)
		return a, cred, false, ErrAccessEnded
	}
	return a, cred, owner && a.Role == RoleFull && a.AllBots, nil
}

// EndSession deletes one session.
func (s *Store) EndSession(ctx context.Context, token string) {
	_, _ = s.DB.W.ExecContext(ctx, `DELETE FROM web_sessions WHERE token_hash = ?`, hash(token))
}

// Prune drops expired sessions, invites and passkeys never approved.
func (s *Store) Prune(ctx context.Context) {
	now := time.Now()
	_, _ = s.DB.W.ExecContext(ctx, `DELETE FROM web_mcp_grants WHERE expires_at <= ? OR (access_hash IS NULL AND code_until <= ?)`, now.Unix(), now.Unix())
	_, _ = s.DB.W.ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at < ?`, now.Unix())
	_, _ = s.DB.W.ExecContext(ctx, `DELETE FROM web_invites WHERE expires_at < ?`, now.Add(-7*24*time.Hour).Unix())
	_, _ = s.DB.W.ExecContext(ctx, `DELETE FROM web_credentials WHERE approved = 0 AND created_at < ?`, now.Add(-PendingTTL).Unix())
}
