-- 0003_email_links: single-use email sign-in links. Only the token hash
-- is stored; links expire after one hour and are consumed atomically.
CREATE TABLE IF NOT EXISTS email_links (
	token_hash TEXT PRIMARY KEY,
	email TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	used_at TEXT,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_email_links_email ON email_links (email);
