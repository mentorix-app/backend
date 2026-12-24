-- iOS push device registrations.

-- name: LockPushRegistration :exec
-- Held until the transaction ends. Registrations take it for the user, so that the cap
-- counts one at a time, and then for the token, so that two of one phone go one after the
-- other.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg('key')::text, 41));

-- name: DeleteOtherPushDevicesWithToken :exec
-- A reinstalled app has a new installation id and may keep the token: its old row goes,
-- whoever owned it.
DELETE FROM mentorix.user_push_devices
WHERE push_token = sqlc.arg('push_token')
  AND apns_environment = sqlc.arg('apns_environment')
  AND installation_id <> sqlc.arg('installation_id');

-- name: UpsertPushDevice :exec
-- The row of an installation moves to whoever registers it. clock_timestamp: a later
-- registration must be later than anything a sender read before it.
INSERT INTO mentorix.user_push_devices (
  user_id, installation_id, platform, apns_environment, push_token, app_version, locale, last_seen_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, clock_timestamp())
ON CONFLICT (installation_id) DO UPDATE
SET user_id = EXCLUDED.user_id,
    platform = EXCLUDED.platform,
    apns_environment = EXCLUDED.apns_environment,
    push_token = EXCLUDED.push_token,
    app_version = EXCLUDED.app_version,
    locale = EXCLUDED.locale,
    last_seen_at = EXCLUDED.last_seen_at;

-- name: TrimPushDevices :exec
-- Keeps the user's ten most recently seen devices. The installation just registered is one
-- of them, whatever the others say.
DELETE FROM mentorix.user_push_devices p
WHERE p.user_id = sqlc.arg('user_id')
  AND p.installation_id <> sqlc.arg('installation_id')
  AND p.id NOT IN (
    SELECT d.id
    FROM mentorix.user_push_devices d
    WHERE d.user_id = sqlc.arg('user_id')
      AND d.installation_id <> sqlc.arg('installation_id')
    ORDER BY d.last_seen_at DESC, d.id
    LIMIT 9
  );

-- name: DeletePushDevice :exec
DELETE FROM mentorix.user_push_devices
WHERE installation_id = sqlc.arg('installation_id')
  AND user_id = sqlc.arg('user_id');

-- name: ListActivePushDevices :many
-- The devices a notification goes to: the most recently seen first, at most five.
SELECT id, apns_environment, push_token, locale, last_seen_at
FROM mentorix.user_push_devices
WHERE user_id = sqlc.arg('user_id')
  AND last_seen_at >= sqlc.arg('seen_since')
ORDER BY last_seen_at DESC, id
LIMIT 5;

-- name: DeleteDeadPushDevice :execrows
-- Removes a device Apple refused, unless it registered again since: another token or
-- environment, or a registration after seen_before.
DELETE FROM mentorix.user_push_devices
WHERE id = sqlc.arg('id')
  AND push_token = sqlc.arg('push_token')
  AND apns_environment = sqlc.arg('apns_environment')
  AND last_seen_at <= sqlc.arg('seen_before');

-- name: MovePushDevices :exec
-- Telegram link merge: the app's devices go to the surviving account.
UPDATE mentorix.user_push_devices
SET user_id = sqlc.arg('to_user_id')
WHERE user_id = sqlc.arg('from_user_id');
