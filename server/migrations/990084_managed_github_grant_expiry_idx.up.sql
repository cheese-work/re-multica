CREATE INDEX CONCURRENTLY IF NOT EXISTS managed_github_grant_expiry_idx ON managed_github_grant (expires_at);
