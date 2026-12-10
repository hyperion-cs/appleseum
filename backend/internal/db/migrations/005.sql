-- Inactive Apple sessions for accounts remembered by one browser workspace.
-- Their secrets use the same workspace key and session id as the active session.
CREATE TABLE saved_account_sessions (
 session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
 account_id TEXT NOT NULL REFERENCES accounts(id),
 device_id TEXT NOT NULL REFERENCES devices(id),
 authenticated_at TEXT NOT NULL DEFAULT '',
 last_success_at TEXT NOT NULL DEFAULT '',
 storefront TEXT NOT NULL DEFAULT '',
 pod TEXT NOT NULL DEFAULT '',
 bag BLOB,
 secrets BLOB NOT NULL,
 password_saved INTEGER NOT NULL DEFAULT 0 CHECK(password_saved IN (0,1)),
 PRIMARY KEY(session_id,account_id)
);

PRAGMA user_version=5;
