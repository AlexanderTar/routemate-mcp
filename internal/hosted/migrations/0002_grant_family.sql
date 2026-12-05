-- 0002_grant_family: link a grant to the token family it issued, so a
-- replayed code can burn the whole family (replay defence).
ALTER TABLE oauth_grants ADD COLUMN family_id TEXT NOT NULL DEFAULT '';
