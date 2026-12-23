package identity

// Times are unix milliseconds. Columns named *hash hold SHA-256 of a 256-bit random value, or
// an HMAC where the value is short enough to guess.
var schema = []string{`
CREATE TABLE users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,        -- lower case, always verified: unverified sign-ups live in signups
	name TEXT NOT NULL,
	password_hash TEXT NOT NULL,       -- '' until the owner sets one with a reset link
	totp_secret BLOB,                  -- encrypted; set = two-factor is on
	totp_last_step INTEGER NOT NULL DEFAULT 0,
	totp_pending BLOB,                 -- encrypted; set up but not confirmed
	totp_pending_until INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE TABLE recovery_codes (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	hash BLOB NOT NULL,
	PRIMARY KEY (user_id, hash)
);
CREATE TABLE signups (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL,
	name TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	browser_hash BLOB NOT NULL,        -- proves that the verifier is the one who chose the password
	code_hash BLOB NOT NULL,
	code_expires_at INTEGER NOT NULL,
	tries INTEGER NOT NULL DEFAULT 0,
	browser_tries INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE INDEX signups_email ON signups(email, created_at);
CREATE TABLE orgs (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE members (
	org_id TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	role TEXT NOT NULL CHECK (role IN ('owner','admin','member')),
	created_at INTEGER NOT NULL,
	PRIMARY KEY (org_id, user_id)
);
CREATE INDEX members_user ON members(user_id, created_at);
CREATE TABLE org_deletions (             -- outbox: data still to be erased by OnOrgDeleted
	org_id TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL
);
CREATE TABLE invites (
	id TEXT PRIMARY KEY,
	org_id TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	email TEXT NOT NULL,
	role TEXT NOT NULL,
	hash BLOB NOT NULL UNIQUE,
	invited_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	UNIQUE (org_id, email)
);
CREATE TABLE sessions (
	id TEXT PRIMARY KEY,
	hash BLOB NOT NULL UNIQUE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client TEXT NOT NULL,
	ip TEXT NOT NULL,
	user_agent TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id, last_seen_at);
CREATE TABLE devices (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	hash BLOB NOT NULL,
	last_seen_at INTEGER NOT NULL,
	PRIMARY KEY (user_id, hash)
);
CREATE TABLE login_challenges (
	hash BLOB PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client TEXT NOT NULL,
	tries INTEGER NOT NULL DEFAULT 0,
	expires_at INTEGER NOT NULL
);
CREATE TABLE password_resets (
	hash BLOB PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);
CREATE TABLE api_tokens (
	id TEXT PRIMARY KEY,
	hash BLOB NOT NULL UNIQUE,
	org_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	name TEXT NOT NULL,
	prefix TEXT NOT NULL,
	scopes TEXT NOT NULL,              -- space separated
	datasets TEXT NOT NULL,            -- space separated, '' = all
	created_at INTEGER NOT NULL,
	last_used_at INTEGER,
	expires_at INTEGER,
	-- A token cannot outlive its creator's membership.
	FOREIGN KEY (org_id, user_id) REFERENCES members(org_id, user_id) ON DELETE CASCADE
);
CREATE INDEX api_tokens_org ON api_tokens(org_id, created_at);
CREATE TABLE oauth_clients (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	redirect_uris TEXT NOT NULL,       -- JSON array
	created_at INTEGER NOT NULL
);
CREATE TABLE oauth_requests (
	hash BLOB PRIMARY KEY,
	client_id TEXT NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
	redirect_uri TEXT NOT NULL,
	scopes TEXT NOT NULL,
	state TEXT NOT NULL,
	code_challenge TEXT NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE oauth_grants (
	id TEXT PRIMARY KEY,
	client_id TEXT NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
	org_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	scopes TEXT NOT NULL,
	redirect_uri TEXT NOT NULL,
	code_hash BLOB NOT NULL UNIQUE,
	code_challenge TEXT NOT NULL,
	code_expires_at INTEGER NOT NULL,
	code_used_at INTEGER,
	created_at INTEGER NOT NULL,
	last_used_at INTEGER,
	expires_at INTEGER NOT NULL,
	FOREIGN KEY (org_id, user_id) REFERENCES members(org_id, user_id) ON DELETE CASCADE
);
CREATE INDEX oauth_grants_user ON oauth_grants(org_id, user_id);
CREATE INDEX oauth_grants_client ON oauth_grants(client_id);
CREATE TABLE oauth_tokens (
	hash BLOB PRIMARY KEY,
	grant_id TEXT NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
	kind TEXT NOT NULL CHECK (kind IN ('access','refresh')),
	expires_at INTEGER NOT NULL,
	used_at INTEGER                    -- refresh tokens only: rotated away; using it again is theft
);
CREATE INDEX oauth_tokens_grant ON oauth_tokens(grant_id);
CREATE TABLE device_codes (
	hash BLOB PRIMARY KEY,
	user_code_hash BLOB NOT NULL UNIQUE,
	ip TEXT NOT NULL,
	user_agent TEXT NOT NULL,
	state TEXT NOT NULL CHECK (state IN ('pending','approved','denied')),
	user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
	interval_s INTEGER NOT NULL,
	last_poll_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE audit (
	id TEXT PRIMARY KEY,
	org_id TEXT NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
	time INTEGER NOT NULL,
	actor TEXT NOT NULL,
	actor_kind TEXT NOT NULL,          -- session|token|oauth|system
	action TEXT NOT NULL,
	target TEXT NOT NULL,
	ip TEXT NOT NULL,
	meta TEXT NOT NULL
);
CREATE INDEX audit_org ON audit(org_id, id);
CREATE INDEX audit_time ON audit(time);
CREATE TABLE mail_queue (
	id TEXT PRIMARY KEY,
	sealed BLOB NOT NULL,              -- encrypted: mails carry codes and links
	attempts INTEGER NOT NULL DEFAULT 0,
	next_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE INDEX mail_queue_next ON mail_queue(next_at);
`, `
CREATE TABLE setups (
	id TEXT PRIMARY KEY,
	hash BLOB NOT NULL UNIQUE,
	org_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	manage INTEGER NOT NULL,           -- the agent may create monitors and dashboards
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,       -- of the code
	claimed_at INTEGER,
	agent TEXT NOT NULL DEFAULT '',
	app TEXT NOT NULL DEFAULT '',
	ip TEXT NOT NULL DEFAULT '',
	ingest_token TEXT NOT NULL DEFAULT '',
	agent_token TEXT NOT NULL DEFAULT '',
	steps TEXT NOT NULL DEFAULT '[]',  -- JSON, text from the agent
	questions TEXT NOT NULL DEFAULT '[]',
	FOREIGN KEY (org_id, user_id) REFERENCES members(org_id, user_id) ON DELETE CASCADE
);
CREATE INDEX setups_user ON setups(org_id, user_id, created_at);
CREATE INDEX setups_agent ON setups(agent_token);
`}
