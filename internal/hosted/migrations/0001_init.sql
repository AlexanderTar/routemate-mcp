-- 0001_init: the whole hosted schema. This package owns these tables;
-- later packages add a new numbered migration only if a column is missing.
CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	firebase_uid TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	deleted_at TEXT
);

CREATE TABLE IF NOT EXISTS sessions (
	id_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	csrf_hash TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions (user_id);

CREATE TABLE IF NOT EXISTS oauth_clients (
	client_id TEXT PRIMARY KEY,
	redirect_uris TEXT NOT NULL,
	created_at TEXT NOT NULL
);

-- Single-use authorization code grants. Only the code hash is stored.
CREATE TABLE IF NOT EXISTS oauth_grants (
	code_hash TEXT PRIMARY KEY,
	client_id TEXT NOT NULL REFERENCES oauth_clients (client_id),
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	redirect_uri TEXT NOT NULL,
	code_challenge TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	used_at TEXT,
	created_at TEXT NOT NULL
);

-- Access and refresh tokens. Only hashes are stored. Refresh tokens link
-- into families so a replayed (rotated) token burns the whole family.
CREATE TABLE IF NOT EXISTS oauth_tokens (
	token_hash TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	client_id TEXT NOT NULL,
	family_id TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	revoked_at TEXT,
	replaced_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tokens_family ON oauth_tokens (family_id);

CREATE TABLE IF NOT EXISTS api_keys (
	key_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	created_at TEXT NOT NULL,
	revoked_at TEXT,
	last_used_at TEXT
);

CREATE TABLE IF NOT EXISTS budgets (
	user_id TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
	minute_limit INTEGER NOT NULL,
	day_limit INTEGER NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS stripe_customers (
	user_id TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
	customer_id TEXT NOT NULL UNIQUE
);

CREATE TABLE IF NOT EXISTS stripe_subscriptions (
	user_id TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
	subscription_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	current_period_end TEXT,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS processed_events (
	event_id TEXT PRIMARY KEY,
	created_at TEXT NOT NULL
);
