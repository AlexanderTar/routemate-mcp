-- 0004_client_name: the account page lists connected apps by name, which
-- the OAuth core never stored (redirect URIs give the host, not a name).
ALTER TABLE oauth_clients ADD COLUMN name TEXT NOT NULL DEFAULT '';
