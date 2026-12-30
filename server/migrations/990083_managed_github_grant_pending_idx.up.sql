-- old-version-safe: Builds a concurrent partial index only on the new grant table, which the previous server does not query.
CREATE INDEX CONCURRENTLY IF NOT EXISTS managed_github_grant_pending_idx ON managed_github_grant (next_attempt_at)
    WHERE pending_revoke AND sealed_token IS NOT NULL;
