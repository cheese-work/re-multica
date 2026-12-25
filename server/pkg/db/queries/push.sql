-- name: UpsertPushSubscription :one
-- The endpoint is the key, so a new login in the same browser takes the row
-- over. Another account must also present the browser's keys: knowing the
-- endpoint alone returns no row.
INSERT INTO push_subscription (id, user_id, endpoint, p256dh, auth, session_id, session_valid_until)
VALUES (@id, @user_id, @endpoint, @p256dh, @auth, @session_id, @session_valid_until)
ON CONFLICT (endpoint) DO UPDATE SET
    user_id = EXCLUDED.user_id, p256dh = EXCLUDED.p256dh, auth = EXCLUDED.auth,
    session_id = EXCLUDED.session_id, session_valid_until = EXCLUDED.session_valid_until
WHERE push_subscription.user_id = EXCLUDED.user_id
   OR (push_subscription.p256dh = EXCLUDED.p256dh AND push_subscription.auth = EXCLUDED.auth)
RETURNING id;

-- name: ListPushSubscriptionsByUser :many
SELECT id, endpoint, created_at FROM push_subscription WHERE user_id = @user_id ORDER BY created_at, id;

-- name: DeletePushSubscriptionByEndpoint :exec
DELETE FROM push_subscription WHERE endpoint = @endpoint AND user_id = @user_id;

-- name: DeletePushSubscriptionsBySession :exec
DELETE FROM push_subscription WHERE session_id = @session_id;
