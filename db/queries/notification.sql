-- Notification outbox and per-user notification settings.

-- name: InsertNotification :exec
-- Runs in the transaction of the change that caused the event. A repeat of the same event
-- (same dedupe_key) is ignored.
INSERT INTO mentorix.notification_outbox (user_id, event_type, payload, dedupe_key)
VALUES ($1, $2, $3, $4)
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: ClaimNotification :one
-- Takes the oldest due row and leases it: next_attempt_at moves to the end of the lease, so
-- no other sender takes the row while it is being sent. SKIP LOCKED lets a second sender
-- take the next row instead of waiting.
UPDATE mentorix.notification_outbox
SET attempts = attempts + 1,
    next_attempt_at = sqlc.arg('lease_until')
WHERE id = (
  SELECT o.id
  FROM mentorix.notification_outbox o
  WHERE o.status = 'pending'
    AND o.next_attempt_at <= sqlc.arg('now')
  ORDER BY o.next_attempt_at, o.created_at, o.id
  FOR UPDATE SKIP LOCKED
  LIMIT 1
)
RETURNING id, user_id, event_type, payload, attempts, created_at;

-- name: MarkNotificationSent :execrows
-- This and the next two write only for the current holder of the row: the same recipient
-- and the same attempt as the claim. A later claim or an account merge changes one of them.
UPDATE mentorix.notification_outbox
SET status = 'sent',
    channel = sqlc.arg('channel'),
    sent_at = sqlc.arg('sent_at'),
    last_error = ''
WHERE id = sqlc.arg('id')
  AND user_id = sqlc.arg('user_id')
  AND attempts = sqlc.arg('attempts')
  AND status = 'pending';

-- name: FinishNotification :execrows
-- Ends a row that will not be sent: status skipped or failed, with a reason code.
UPDATE mentorix.notification_outbox
SET status = sqlc.arg('status'),
    last_error = sqlc.arg('last_error')
WHERE id = sqlc.arg('id')
  AND user_id = sqlc.arg('user_id')
  AND attempts = sqlc.arg('attempts')
  AND status = 'pending';

-- name: RetryNotification :execrows
UPDATE mentorix.notification_outbox
SET next_attempt_at = sqlc.arg('next_attempt_at'),
    last_error = sqlc.arg('last_error')
WHERE id = sqlc.arg('id')
  AND user_id = sqlc.arg('user_id')
  AND attempts = sqlc.arg('attempts')
  AND status = 'pending';

-- name: DeferNotification :execrows
-- Puts back a row whose channel is paused: nothing was tried, so the claim does not count
-- as an attempt. Fenced like the outcomes.
UPDATE mentorix.notification_outbox
SET attempts = attempts - 1,
    next_attempt_at = sqlc.arg('next_attempt_at'),
    last_error = sqlc.arg('last_error')
WHERE id = sqlc.arg('id')
  AND user_id = sqlc.arg('user_id')
  AND attempts = sqlc.arg('attempts')
  AND status = 'pending';

-- name: ExpireNotifications :execrows
-- Skips due rows that are too old to be worth sending. A leased row is not due, so a row
-- that is being sent is left alone.
UPDATE mentorix.notification_outbox
SET status = 'skipped',
    last_error = 'expired'
WHERE status = 'pending'
  AND next_attempt_at <= sqlc.arg('now')
  AND created_at <= CASE
        WHEN event_type = 'trainer_reply' THEN sqlc.arg('reply_cutoff')::timestamptz
        ELSE sqlc.arg('program_cutoff')::timestamptz
      END;

-- name: PruneNotifications :execrows
DELETE FROM mentorix.notification_outbox
WHERE status <> 'pending'
  AND created_at < sqlc.arg('cutoff');

-- name: GetProgramAssignmentNotice :one
-- The current state of the assignment a program notification is about.
SELECT
  pa.completion_cycle_id,
  pa.program_version_id,
  pv.name,
  pv.name_ru
FROM mentorix.program_assignments pa
JOIN mentorix.program_versions pv ON pv.id = pa.program_version_id
WHERE pa.id = sqlc.arg('assignment_id')
  AND pa.client_user_id = sqlc.arg('recipient_user_id');

-- name: GetTrainerReplyNotice :one
SELECT
  cm.trainer_id,
  cm.comment_text,
  c.program_name,
  c.program_name_ru,
  c.week_number,
  c.day_number,
  c.result_text
FROM mentorix.client_workout_completion_comments cm
JOIN mentorix.client_workout_completions c ON c.id = cm.client_workout_completion_id
WHERE cm.id = sqlc.arg('comment_id')
  AND c.client_user_id = sqlc.arg('recipient_user_id');

-- name: GetNotificationSettings :one
SELECT trainer_replies, program_updates, leaderboard_new, leaderboard_overtaken, leaderboard_reactions
FROM mentorix.user_notification_settings
WHERE user_id = $1;

-- name: UpsertNotificationSettings :exec
-- modified_at moves only when a value changes.
INSERT INTO mentorix.user_notification_settings AS s (
  user_id, trainer_replies, program_updates, leaderboard_new, leaderboard_overtaken, leaderboard_reactions
) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (user_id) DO UPDATE
SET trainer_replies = EXCLUDED.trainer_replies,
    program_updates = EXCLUDED.program_updates,
    leaderboard_new = EXCLUDED.leaderboard_new,
    leaderboard_overtaken = EXCLUDED.leaderboard_overtaken,
    leaderboard_reactions = EXCLUDED.leaderboard_reactions,
    modified_at = now()
WHERE (s.trainer_replies, s.program_updates, s.leaderboard_new, s.leaderboard_overtaken, s.leaderboard_reactions)
  IS DISTINCT FROM
  (EXCLUDED.trainer_replies, EXCLUDED.program_updates, EXCLUDED.leaderboard_new, EXCLUDED.leaderboard_overtaken, EXCLUDED.leaderboard_reactions);

-- name: MoveNotificationSettings :exec
-- Telegram link merge: the settings chosen in the app replace those of the surviving account.
-- The source row goes with its user.
INSERT INTO mentorix.user_notification_settings (
  user_id, trainer_replies, program_updates, leaderboard_new, leaderboard_overtaken, leaderboard_reactions, modified_at
)
SELECT sqlc.arg('to_user_id')::uuid, f.trainer_replies, f.program_updates, f.leaderboard_new,
       f.leaderboard_overtaken, f.leaderboard_reactions, f.modified_at
FROM mentorix.user_notification_settings f
WHERE f.user_id = sqlc.arg('from_user_id')::uuid
ON CONFLICT (user_id) DO UPDATE
SET trainer_replies = EXCLUDED.trainer_replies,
    program_updates = EXCLUDED.program_updates,
    leaderboard_new = EXCLUDED.leaderboard_new,
    leaderboard_overtaken = EXCLUDED.leaderboard_overtaken,
    leaderboard_reactions = EXCLUDED.leaderboard_reactions,
    modified_at = EXCLUDED.modified_at;

-- name: MovePendingNotifications :exec
UPDATE mentorix.notification_outbox
SET user_id = sqlc.arg('to_user_id')
WHERE user_id = sqlc.arg('from_user_id')
  AND status = 'pending';
