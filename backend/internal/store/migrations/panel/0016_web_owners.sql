-- Owner privileges are granted locally to one approved passkey. The
-- access role stays "full" and grants no owner powers on its own.
CREATE TABLE web_owner_grants (
    credential_id BLOB PRIMARY KEY NOT NULL REFERENCES web_credentials(id) ON DELETE CASCADE,
    access_id INTEGER NOT NULL REFERENCES web_access(id) ON DELETE CASCADE,
    granted_at INTEGER NOT NULL
);
CREATE INDEX web_owner_grants_access ON web_owner_grants(access_id);

-- Only an assertion which starts a new web login may create this link.
-- Existing sessions, invite polling and OAuth grants never acquire it.
CREATE TABLE web_owner_sessions (
    token_hash BLOB PRIMARY KEY NOT NULL REFERENCES web_sessions(token_hash) ON DELETE CASCADE,
    credential_id BLOB NOT NULL REFERENCES web_owner_grants(credential_id) ON DELETE CASCADE
);
CREATE INDEX web_owner_sessions_key ON web_owner_sessions(credential_id);

-- A later re-approval or extension must not restore former owner sessions.
CREATE TRIGGER web_owner_access_change
AFTER UPDATE OF role, all_bots, expires_at ON web_access
WHEN NEW.role <> 'full' OR NEW.all_bots <> 1 OR NEW.expires_at IS NOT OLD.expires_at
BEGIN
    DELETE FROM web_owner_grants WHERE access_id = OLD.id;
END;
CREATE TRIGGER web_owner_key_change
AFTER UPDATE OF access_id, public_key, alg, approved ON web_credentials
WHEN NEW.approved <> 1 OR NEW.access_id <> OLD.access_id
     OR NEW.public_key <> OLD.public_key OR NEW.alg <> OLD.alg
BEGIN
    DELETE FROM web_owner_grants WHERE credential_id = OLD.id;
END;
