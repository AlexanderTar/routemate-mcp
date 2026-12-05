-- 0005_admin: the operator's decisions. comped_at is the only record of
-- complimentary access (billing state lives in stripe_subscriptions, which
-- Stripe overwrites); settings holds the sign-up cap.
ALTER TABLE users ADD COLUMN comped_at TEXT;
ALTER TABLE users ADD COLUMN suspended_at TEXT;
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS signup_allowlist (
	email TEXT PRIMARY KEY,
	created_at TEXT NOT NULL
);
