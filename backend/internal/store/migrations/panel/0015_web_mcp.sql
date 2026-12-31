-- An approved passkey can delegate its bot scope to a native public client.
-- Never persist codes, bearer or refresh tokens in the clear.
CREATE TABLE web_mcp_grants (
    id            TEXT PRIMARY KEY,
    access_id     INTEGER NOT NULL REFERENCES web_access(id) ON DELETE CASCADE,
    credential_id BLOB NOT NULL REFERENCES web_credentials(id) ON DELETE CASCADE,
    role          TEXT NOT NULL CHECK (role IN ('view', 'manage')),
    all_bots      INTEGER NOT NULL,
    bots          TEXT NOT NULL,
    client_id     TEXT NOT NULL,
    resource      TEXT NOT NULL,
    redirect_uri  TEXT NOT NULL,
    challenge     TEXT NOT NULL,
    code_hash     BLOB NOT NULL UNIQUE,
    code_until    INTEGER NOT NULL,
    access_hash   BLOB UNIQUE,
    access_until  INTEGER,
    refresh_hash  BLOB UNIQUE,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL
);
CREATE INDEX web_mcp_grants_access ON web_mcp_grants(access_id);
CREATE INDEX web_mcp_grants_expiry ON web_mcp_grants(expires_at);
CREATE TABLE web_mcp_spent (
    token_hash BLOB PRIMARY KEY,
    grant_id   TEXT NOT NULL REFERENCES web_mcp_grants(id) ON DELETE CASCADE
);
CREATE INDEX web_mcp_spent_grant ON web_mcp_spent(grant_id);
