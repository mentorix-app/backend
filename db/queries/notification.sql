-- Notification outbox and per-user notification settings.

-- name: InsertNotification :exec
-- Runs in the transaction of the change that caused the event. A repeat of the same event
-- (same dedupe_key) is ignored. Without next_attempt_at the row is due at once.
INSERT INTO mentorix.notification_outbox (user_id, event_type, payload, dedupe_key, next_attempt_at)
VALUES (
  sqlc.arg('user_id'), sqlc.arg('event_type'), sqlc.arg('payload'), sqlc.narg('dedupe_key'),
  COALESCE(sqlc.narg('next_attempt_at')::timestamptz, now())
)
ON CONFLICT (dedupe_key) DO NOTHING;

-- The next two write rows for athletes other than the one who made the change. SKIP LOCKED
-- leaves out anyone whose user row is locked FOR UPDATE: an account deletion, a trainer
-- activation, or the app account of a Telegram link merge in progress (the surviving
-- account's lock does not conflict). The change must not wait for it, nor fail because of
-- it. A skipped athlete gets no message about it. The row lock holds the account until the commit.

-- name: InsertLeaderboardNewNotifications :exec
-- One row for every participant of a leaderboard that was just created.
INSERT INTO mentorix.notification_outbox (user_id, event_type, payload, dedupe_key, next_attempt_at)
SELECT
  u.id, 'leaderboard_new', sqlc.arg('payload')::jsonb,
  'leaderboard_new:' || sqlc.arg('leaderboard_id')::uuid::text || ':' || u.id::text,
  sqlc.arg('next_attempt_at')::timestamptz
FROM mentorix.program_block_leaderboard_participants p
JOIN mentorix.users u ON u.id = p.client_user_id
WHERE p.program_block_leaderboard_id = sqlc.arg('leaderboard_id')::uuid
ORDER BY u.id
FOR KEY SHARE OF u SKIP LOCKED
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: InsertLeaderboardOvertakenNotifications :exec
-- One row for an athlete and a leaderboard in 24 hours. A sent one uses up the day after it
-- was sent, a failed one the day after it was written, and a pending one counts however old
-- it is. A skipped one is queued again with the new event. A pending one only takes the new
-- payload: it may be claimed by a worker, which finishes it by its attempts, or waiting to
-- be retried, so its attempts and time stay. The caller holds the leaderboard row, so two
-- writes cannot both insert. Only the rows of the users locked here are touched.
WITH recipients AS (
  SELECT u.id
  FROM mentorix.users u
  WHERE u.id = ANY(sqlc.arg('user_ids')::uuid[])
  ORDER BY u.id
  FOR KEY SHARE SKIP LOCKED
), latest AS (
  SELECT DISTINCT ON (o.user_id) o.id, o.user_id
  FROM mentorix.notification_outbox o
  JOIN recipients r ON r.id = o.user_id
  WHERE o.event_type = 'leaderboard_overtaken'
    AND o.payload->>'leaderboard_id' = sqlc.arg('leaderboard_id')::uuid::text
    AND (o.status = 'pending' OR COALESCE(o.sent_at, o.created_at) > now() - interval '24 hours')
  -- A link merge can leave an athlete two rows: one that used up the day comes first, then a
  -- waiting one, so a skipped row is not queued next to it.
  ORDER BY o.user_id, (o.status IN ('sent', 'failed')) DESC, (o.status = 'pending') DESC, o.created_at DESC
), updated AS (
  UPDATE mentorix.notification_outbox o
  SET payload = sqlc.arg('payload')::jsonb,
      status = 'pending',
      attempts = CASE WHEN o.status = 'skipped' THEN 0 ELSE o.attempts END,
      next_attempt_at = CASE WHEN o.status = 'skipped' THEN now() ELSE o.next_attempt_at END,
      last_error = CASE WHEN o.status = 'skipped' THEN '' ELSE o.last_error END,
      -- The day and the time to live count from the event that is sent.
      created_at = CASE WHEN o.status = 'skipped' THEN now() ELSE o.created_at END
  FROM latest
  WHERE o.id = latest.id
    AND o.status IN ('pending', 'skipped')
)
INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
SELECT r.id, 'leaderboard_overtaken', sqlc.arg('payload')::jsonb
FROM recipients r
WHERE NOT EXISTS (SELECT 1 FROM latest l WHERE l.user_id = r.id);

-- name: InsertLeaderboardReportedNotification :exec
-- One row for a trainer, a leaderboard and a reported athlete in 24 hours, on the rules of
-- the overtaken one. The new payload also keeps a worker from ending a row it had read as
-- having nothing to report: see FinishNotification.
WITH latest AS (
  SELECT o.id
  FROM mentorix.notification_outbox o
  WHERE o.user_id = sqlc.arg('user_id')
    AND o.event_type = 'leaderboard_reported'
    AND o.payload->>'leaderboard_id' = sqlc.arg('leaderboard_id')::uuid::text
    AND o.payload->>'athlete_user_id' = sqlc.arg('athlete_user_id')::uuid::text
    AND (o.status = 'pending' OR COALESCE(o.sent_at, o.created_at) > now() - interval '24 hours')
  ORDER BY (o.status IN ('sent', 'failed')) DESC, (o.status = 'pending') DESC, o.created_at DESC
  LIMIT 1
), updated AS (
  UPDATE mentorix.notification_outbox o
  SET payload = sqlc.arg('payload')::jsonb,
      status = 'pending',
      attempts = CASE WHEN o.status = 'skipped' THEN 0 ELSE o.attempts END,
      next_attempt_at = CASE WHEN o.status = 'skipped' THEN now() ELSE o.next_attempt_at END,
      last_error = CASE WHEN o.status = 'skipped' THEN '' ELSE o.last_error END,
      created_at = CASE WHEN o.status = 'skipped' THEN now() ELSE o.created_at END
  FROM latest
  WHERE o.id = latest.id
    AND o.status IN ('pending', 'skipped')
)
INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
SELECT sqlc.arg('user_id')::uuid, 'leaderboard_reported', sqlc.arg('payload')::jsonb
WHERE NOT EXISTS (SELECT 1 FROM latest);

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
-- Ends a row that will not be sent: status skipped or failed, with a reason code. A skip is
-- decided from the payload, so it does not end a row whose payload was replaced since the
-- claim; that row is claimed again when the lease ends.
UPDATE mentorix.notification_outbox
SET status = sqlc.arg('status'),
    last_error = sqlc.arg('last_error')
WHERE id = sqlc.arg('id')
  AND user_id = sqlc.arg('user_id')
  AND attempts = sqlc.arg('attempts')
  AND status = 'pending'
  AND (sqlc.arg('status')::text <> 'skipped' OR payload = sqlc.arg('payload')::jsonb);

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
        WHEN event_type IN ('leaderboard_new', 'leaderboard_reactions') THEN sqlc.arg('delayed_cutoff')::timestamptz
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

-- name: GetClockTimestamp :one
-- The database clock at the moment of the call, not at the start of the transaction. The
-- reactions of a result are dated and counted by it.
SELECT clock_timestamp()::timestamptz;

-- The send-time reads of the leaderboard events.

-- name: GetLeaderboardNotice :one
-- No row when the leaderboard is switched off or gone.
SELECT
  l.title,
  EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_participants p
    WHERE p.program_block_leaderboard_id = l.id
      AND p.client_user_id = sqlc.arg('recipient_user_id')::uuid
  ) AS takes_part
FROM mentorix.program_block_leaderboards l
WHERE l.id = sqlc.arg('leaderboard_id')
  AND l.disabled_at IS NULL;

-- name: ListLeaderboardNoticeStandings :many
-- The participants among the users, with the place the ranking gives them: the same
-- participants and the same order as ListLeaderboardStandings. A hidden result counts as
-- none and takes no place.
SELECT s.client_user_id, s.display_name, s.has_result, s.place
FROM (
  SELECT
    p.client_user_id,
    u.display_name,
    (r.id IS NOT NULL AND h.id IS NULL)::boolean AS has_result,
    (RANK() OVER (PARTITION BY (r.id IS NULL), (h.id IS NULL) ORDER BY r.rank_value))::int AS place
  FROM mentorix.program_block_leaderboard_participants p
  JOIN mentorix.users u ON u.id = p.client_user_id
  LEFT JOIN mentorix.program_block_leaderboard_results r
    ON r.program_block_leaderboard_id = p.program_block_leaderboard_id
    AND r.client_user_id = p.client_user_id
  LEFT JOIN mentorix.program_block_leaderboard_hidden_clients h
    ON h.program_block_leaderboard_id = p.program_block_leaderboard_id
    AND h.client_user_id = p.client_user_id
  WHERE p.program_block_leaderboard_id = sqlc.arg('leaderboard_id')
) s
WHERE s.client_user_id = ANY(sqlc.arg('user_ids')::uuid[]);

-- name: GetLeaderboardReportedNotice :one
-- No row when the athlete's result on the leaderboard has no open report or the program is
-- no longer the recipient's. By athlete, not by result: the row may wait while the result
-- is entered again. The name is the reported athlete's.
SELECT l.title, u.display_name
FROM mentorix.program_block_leaderboard_results r
JOIN mentorix.program_block_leaderboards l ON l.id = r.program_block_leaderboard_id
JOIN mentorix.programs p ON p.id = l.program_id
JOIN mentorix.users u ON u.id = r.client_user_id
WHERE r.program_block_leaderboard_id = sqlc.arg('leaderboard_id')
  AND r.client_user_id = sqlc.arg('athlete_user_id')
  AND p.created_by = sqlc.arg('recipient_user_id')
  AND p.deleted_at IS NULL
  AND EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_result_reports x
    WHERE x.program_block_leaderboard_result_id = r.id AND x.resolved_at IS NULL
  );

-- name: LockLeaderboardResultForNotice :one
-- Waits for a reaction that is being written: it holds the row FOR NO KEY UPDATE. Read the
-- clock and count in later statements, so they see what it committed.
SELECT id
FROM mentorix.program_block_leaderboard_results
WHERE id = sqlc.arg('result_id') AND client_user_id = sqlc.arg('owner_user_id')
FOR SHARE;

-- name: ListLeaderboardNoticeReactors :many
-- One row per reaction created from since up to, not including, until and not removed:
-- the earliest first, those without a name last. An athlete who no longer takes part
-- comes after everyone and without a name. A deleted account takes its reactions with it.
-- A hidden result has none to tell of.
SELECT (CASE WHEN p.client_user_id IS NULL THEN '' ELSE u.display_name END)::text AS display_name
FROM mentorix.program_block_leaderboard_result_reactions x
JOIN mentorix.program_block_leaderboard_results r ON r.id = x.program_block_leaderboard_result_id
JOIN mentorix.users u ON u.id = x.user_id
LEFT JOIN mentorix.program_block_leaderboard_participants p
  ON p.program_block_leaderboard_id = r.program_block_leaderboard_id AND p.client_user_id = x.user_id
WHERE x.program_block_leaderboard_result_id = sqlc.arg('result_id')
  AND x.removed_at IS NULL
  AND x.created_at >= sqlc.arg('since')::timestamptz
  AND x.created_at < sqlc.arg('until')::timestamptz
  AND NOT EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_hidden_clients h
    WHERE h.program_block_leaderboard_id = r.program_block_leaderboard_id
      AND h.client_user_id = r.client_user_id
  )
ORDER BY (p.client_user_id IS NULL), (btrim(u.display_name) = ''), x.created_at, x.id;

-- name: GetLeaderboardReactionsSince :one
-- Where the window of a reactions message starts, by its dedupe key.
SELECT (payload->>'since')::timestamptz AS since
FROM mentorix.notification_outbox
WHERE dedupe_key = sqlc.arg('dedupe_key')::text;
