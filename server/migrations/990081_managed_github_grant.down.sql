DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM managed_github_grant WHERE sealed_token IS NOT NULL AND expires_at > now()) THEN
        RAISE EXCEPTION 'Wait for managed GitHub grants to expire or revoke them before rolling back';
    END IF;
END
$$;

DROP TABLE IF EXISTS managed_github_grant;
