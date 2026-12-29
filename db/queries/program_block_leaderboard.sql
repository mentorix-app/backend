-- name: LockProgramBlockLeaderboard :one
-- The row lock serializes the trainer's settings with result writes, which lock the same
-- row. Lock order: user, trainer, program, assignment, then leaderboard.
SELECT id, score_type
FROM mentorix.program_block_leaderboards
WHERE program_id = $1 AND block_key = $2
FOR UPDATE;

-- name: CountProgramBlockLeaderboardResults :one
SELECT count(*)
FROM mentorix.program_block_leaderboard_results
WHERE program_block_leaderboard_id = $1;

-- name: InsertProgramBlockLeaderboard :one
INSERT INTO mentorix.program_block_leaderboards (program_id, block_key, title, score_type, created_by, modified_by)
VALUES (
  sqlc.arg('program_id'), sqlc.arg('block_key'), sqlc.arg('title'), sqlc.arg('score_type'),
  sqlc.arg('user_id'), sqlc.arg('user_id')
)
RETURNING id;

-- name: UpdateProgramBlockLeaderboard :exec
-- Saving the settings also switches the leaderboard on.
UPDATE mentorix.program_block_leaderboards
SET title = sqlc.arg('title'),
    score_type = sqlc.arg('score_type'),
    disabled_at = NULL,
    modified_at = now(),
    modified_by = sqlc.arg('user_id')
WHERE id = sqlc.arg('id');

-- name: DisableProgramBlockLeaderboard :exec
-- A repeat keeps the time of the first switch-off.
UPDATE mentorix.program_block_leaderboards
SET disabled_at = now(),
    modified_at = now(),
    modified_by = sqlc.arg('user_id')
WHERE program_id = sqlc.arg('program_id')
  AND block_key = sqlc.arg('block_key')
  AND disabled_at IS NULL;

-- name: ListEnabledProgramBlockLeaderboards :many
SELECT l.id, l.block_key, l.title, l.score_type,
  (SELECT count(*) FROM mentorix.program_block_leaderboard_results r
   WHERE r.program_block_leaderboard_id = l.id) AS results_count
FROM mentorix.program_block_leaderboards l
WHERE l.program_id = $1 AND l.disabled_at IS NULL;

-- name: BlocksHaveEnabledLeaderboard :one
SELECT EXISTS (
  SELECT 1
  FROM mentorix.program_week_day_blocks b
  JOIN mentorix.program_block_leaderboards l ON l.block_key = b.block_key
  WHERE l.program_id = sqlc.arg('program_id')
    AND l.disabled_at IS NULL
    AND b.id = ANY(sqlc.arg('block_ids')::uuid[])
);

-- name: CopyProgramBlockLeaderboard :exec
-- A copy of a block with a leaderboard that is on gets its own, with no results.
INSERT INTO mentorix.program_block_leaderboards (program_id, block_key, title, score_type, created_by, modified_by)
SELECT src.program_id, sqlc.arg('target_block_key')::uuid, src.title, src.score_type,
  sqlc.arg('user_id')::uuid, sqlc.arg('user_id')::uuid
FROM mentorix.program_block_leaderboards src
WHERE src.program_id = sqlc.arg('program_id')
  AND src.block_key = sqlc.arg('source_block_key')
  AND src.disabled_at IS NULL;

-- A leaderboard is an orphan when its block_key is in neither the working tree nor any
-- saved version, the same rule as for block visibility. An orphan without results is
-- deleted, one with results is switched off.

-- name: DeleteOrphanProgramBlockLeaderboardsForProgram :execrows
DELETE FROM mentorix.program_block_leaderboards l
WHERE l.program_id = $1
  AND NOT EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_results r
    WHERE r.program_block_leaderboard_id = l.id
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_week_day_blocks b
    JOIN mentorix.program_week_days d ON d.id = b.program_week_day_id
    WHERE d.program_id = l.program_id AND b.block_key = l.block_key
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_version_week_day_blocks vb
    JOIN mentorix.program_version_week_days vd
      ON vd.id = vb.program_version_week_day_id
    JOIN mentorix.program_versions v ON v.id = vd.program_version_id
    WHERE v.program_id = l.program_id AND vb.block_key = l.block_key
  );

-- name: DisableOrphanProgramBlockLeaderboardsForProgram :execrows
UPDATE mentorix.program_block_leaderboards l
SET disabled_at = now(), modified_at = now()
WHERE l.program_id = $1
  AND l.disabled_at IS NULL
  AND EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_results r
    WHERE r.program_block_leaderboard_id = l.id
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_week_day_blocks b
    JOIN mentorix.program_week_days d ON d.id = b.program_week_day_id
    WHERE d.program_id = l.program_id AND b.block_key = l.block_key
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_version_week_day_blocks vb
    JOIN mentorix.program_version_week_days vd
      ON vd.id = vb.program_version_week_day_id
    JOIN mentorix.program_versions v ON v.id = vd.program_version_id
    WHERE v.program_id = l.program_id AND vb.block_key = l.block_key
  );

-- name: DeleteOrphanProgramBlockLeaderboards :execrows
DELETE FROM mentorix.program_block_leaderboards l
WHERE NOT EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_results r
    WHERE r.program_block_leaderboard_id = l.id
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_week_day_blocks b
    JOIN mentorix.program_week_days d ON d.id = b.program_week_day_id
    WHERE d.program_id = l.program_id AND b.block_key = l.block_key
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_version_week_day_blocks vb
    JOIN mentorix.program_version_week_days vd
      ON vd.id = vb.program_version_week_day_id
    JOIN mentorix.program_versions v ON v.id = vd.program_version_id
    WHERE v.program_id = l.program_id AND vb.block_key = l.block_key
  );

-- name: DisableOrphanProgramBlockLeaderboards :execrows
UPDATE mentorix.program_block_leaderboards l
SET disabled_at = now(), modified_at = now()
WHERE l.disabled_at IS NULL
  AND EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_results r
    WHERE r.program_block_leaderboard_id = l.id
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_week_day_blocks b
    JOIN mentorix.program_week_days d ON d.id = b.program_week_day_id
    WHERE d.program_id = l.program_id AND b.block_key = l.block_key
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_version_week_day_blocks vb
    JOIN mentorix.program_version_week_days vd
      ON vd.id = vb.program_version_week_day_id
    JOIN mentorix.program_versions v ON v.id = vd.program_version_id
    WHERE v.program_id = l.program_id AND vb.block_key = l.block_key
  );

-- Participants and ranking. Who takes part is defined once, in the view
-- program_block_leaderboard_participants.

-- name: ListClientParticipations :many
-- The switched on leaderboards a client takes part in, with the block of the assigned
-- version and where it is. The optional filters narrow it to one leaderboard, program or
-- trainer.
SELECT
  l.id AS leaderboard_id,
  l.block_key,
  l.title,
  l.score_type,
  p.trainer_id,
  tu.display_name AS trainer_display_name,
  p.program_id,
  p.program_version_id,
  v.name AS program_name,
  v.name_ru AS program_name_ru,
  p.week_number,
  p.day_number,
  p.day_key,
  b.id AS block_id,
  b.block_type,
  b.instruction,
  b.rounds,
  b.duration_sec,
  b.time_cap_sec,
  b.work_sec,
  b.rest_sec
FROM mentorix.program_block_leaderboard_participants p
JOIN mentorix.program_block_leaderboards l
  ON l.id = p.program_block_leaderboard_id AND l.disabled_at IS NULL
JOIN mentorix.program_versions v ON v.id = p.program_version_id
JOIN mentorix.program_version_week_day_blocks b ON b.id = p.program_version_week_day_block_id
JOIN mentorix.trainers t ON t.id = p.trainer_id
JOIN mentorix.users tu ON tu.id = t.user_id
WHERE p.client_user_id = sqlc.arg('client_user_id')
  AND (sqlc.narg('leaderboard_id')::uuid IS NULL OR p.program_block_leaderboard_id = sqlc.narg('leaderboard_id')::uuid)
  AND (sqlc.narg('program_id')::uuid IS NULL OR p.program_id = sqlc.narg('program_id')::uuid)
  AND (sqlc.narg('trainer_id')::uuid IS NULL OR p.trainer_id = sqlc.narg('trainer_id')::uuid)
ORDER BY p.trainer_id, p.program_id, p.week_number, p.day_number, p.block_sort_order, l.id;

-- name: ListLeaderboardStandings :many
-- Every participant of the leaderboards, with the result when there is one. Ranked rows
-- come first in ranking order: equal results share a place, the earlier first. A hidden
-- result takes no place from the others and comes after them; its own place means nothing.
-- ListLeaderboardNoticeStandings ranks the same way.
SELECT
  p.program_block_leaderboard_id AS leaderboard_id,
  p.client_user_id,
  u.display_name,
  u.avatar_file_path,
  COALESCE(ua.etag, '')::text AS avatar_etag,
  r.id AS result_id,
  r.time_sec,
  r.is_capped,
  r.rounds,
  r.reps,
  r.load_kg,
  r.distance_m,
  r.calories,
  r.note,
  r.created_at AS submitted_at,
  r.modified_at,
  rv.version_number,
  (SELECT count(*) FROM mentorix.program_block_leaderboard_result_reactions x
   WHERE x.program_block_leaderboard_result_id = r.id AND x.removed_at IS NULL)::int AS reactions_count,
  EXISTS (
    SELECT 1 FROM mentorix.program_block_leaderboard_result_reactions x
    WHERE x.program_block_leaderboard_result_id = r.id AND x.user_id = sqlc.arg('viewer_user_id')::uuid
      AND x.removed_at IS NULL
  ) AS reacted_by_me,
  h.hidden_at,
  h.reason AS hidden_reason,
  h.edited_after_hidden,
  (RANK() OVER (
    PARTITION BY p.program_block_leaderboard_id, (r.id IS NULL), (h.id IS NULL)
    ORDER BY r.rank_value
  ))::int AS place
FROM mentorix.program_block_leaderboard_participants p
JOIN mentorix.users u ON u.id = p.client_user_id
LEFT JOIN mentorix.user_avatars ua ON ua.user_id = u.id
LEFT JOIN mentorix.program_block_leaderboard_results r
  ON r.program_block_leaderboard_id = p.program_block_leaderboard_id
  AND r.client_user_id = p.client_user_id
LEFT JOIN mentorix.program_versions rv ON rv.id = r.program_version_id
LEFT JOIN mentorix.program_block_leaderboard_hidden_clients h
  ON h.program_block_leaderboard_id = p.program_block_leaderboard_id
  AND h.client_user_id = p.client_user_id
WHERE p.program_block_leaderboard_id = ANY(sqlc.arg('leaderboard_ids')::uuid[])
ORDER BY p.program_block_leaderboard_id, (r.id IS NULL), (r.id IS NOT NULL AND h.id IS NOT NULL), r.rank_value, r.created_at, r.id, u.display_name, u.id;

-- name: ListLeaderboardBlockExercises :many
SELECT
  e.id,
  e.exercise_id,
  ex.name AS exercise_name,
  ex.name_ru AS exercise_name_ru,
  e.sort_order,
  e.sets,
  e.reps,
  e.instruction,
  e.created_at,
  ex.video_url,
  ex.preview_image_url,
  ex.description,
  ex.description_ru
FROM mentorix.program_version_week_day_block_exercises e
JOIN mentorix.exercises ex ON ex.id = e.exercise_id
WHERE e.program_version_week_day_block_id = $1
ORDER BY e.sort_order, e.id;

-- Writing a result. The transaction locks the user row (key share), then the leaderboard.

-- name: LockLeaderboardForResult :one
-- Serializes the result writes of one leaderboard with each other and with the trainer's
-- settings. Athletes delete their results without this lock, so a result read after it can
-- still disappear before the commit.
SELECT id
FROM mentorix.program_block_leaderboards
WHERE id = $1
FOR NO KEY UPDATE;

-- name: UpsertLeaderboardResult :execrows
-- Writes only while the athlete takes part and is still on the version the caller read. A
-- reassignment or sync that committed before this statement makes it write nothing.
INSERT INTO mentorix.program_block_leaderboard_results (
  program_block_leaderboard_id, client_user_id, program_version_id,
  time_sec, is_capped, rounds, reps, load_kg, distance_m, calories,
  rank_value, note, created_at, modified_at
)
SELECT
  p.program_block_leaderboard_id, p.client_user_id, p.program_version_id,
  sqlc.narg('time_sec')::int, sqlc.arg('is_capped')::boolean, sqlc.narg('rounds')::int,
  sqlc.narg('reps')::int, sqlc.narg('load_kg')::numeric, sqlc.narg('distance_m')::int,
  sqlc.narg('calories')::int, sqlc.arg('rank_value')::numeric, sqlc.arg('note')::text,
  sqlc.arg('written_at')::timestamptz, sqlc.arg('written_at')::timestamptz
FROM mentorix.program_block_leaderboard_participants p
WHERE p.program_block_leaderboard_id = sqlc.arg('leaderboard_id')::uuid
  AND p.client_user_id = sqlc.arg('client_user_id')::uuid
  AND p.program_version_id = sqlc.arg('program_version_id')::uuid
ON CONFLICT (program_block_leaderboard_id, client_user_id) DO UPDATE SET
  program_version_id = EXCLUDED.program_version_id,
  time_sec = EXCLUDED.time_sec,
  is_capped = EXCLUDED.is_capped,
  rounds = EXCLUDED.rounds,
  reps = EXCLUDED.reps,
  load_kg = EXCLUDED.load_kg,
  distance_m = EXCLUDED.distance_m,
  calories = EXCLUDED.calories,
  rank_value = EXCLUDED.rank_value,
  note = EXCLUDED.note,
  modified_at = EXCLUDED.modified_at;

-- name: DeleteLeaderboardResult :exec
DELETE FROM mentorix.program_block_leaderboard_results
WHERE program_block_leaderboard_id = $1 AND client_user_id = $2;

-- Reactions. The transaction locks the two user rows (key share, in id order), then the
-- result row. It takes no leaderboard lock.

-- name: GetLeaderboardResultOwner :one
SELECT r.program_block_leaderboard_id, r.client_user_id, (h.id IS NOT NULL)::boolean AS hidden
FROM mentorix.program_block_leaderboard_results r
LEFT JOIN mentorix.program_block_leaderboard_hidden_clients h
  ON h.program_block_leaderboard_id = r.program_block_leaderboard_id AND h.client_user_id = r.client_user_id
WHERE r.id = $1;

-- name: ListLeaderboardParticipantsAmong :many
-- Which of the users take part in the leaderboard, while it is on.
SELECT p.client_user_id
FROM mentorix.program_block_leaderboard_participants p
JOIN mentorix.program_block_leaderboards l
  ON l.id = p.program_block_leaderboard_id AND l.disabled_at IS NULL
WHERE p.program_block_leaderboard_id = sqlc.arg('leaderboard_id')
  AND p.client_user_id = ANY(sqlc.arg('user_ids')::uuid[]);

-- name: HasLeaderboardResult :one
SELECT EXISTS (
  SELECT 1 FROM mentorix.program_block_leaderboard_results
  WHERE program_block_leaderboard_id = $1 AND client_user_id = $2
);

-- name: LockUsersForKeyShare :many
-- In id order, the order the Telegram link merge locks two users in.
SELECT id
FROM mentorix.users
WHERE id = ANY(sqlc.arg('user_ids')::uuid[])
ORDER BY id
FOR KEY SHARE;

-- name: LockLeaderboardResultForReaction :one
-- Serializes the reactions on one result, and with them its notification time.
SELECT reactions_notify_at
FROM mentorix.program_block_leaderboard_results
WHERE id = $1
FOR NO KEY UPDATE;

-- name: InsertLeaderboardReaction :execrows
INSERT INTO mentorix.program_block_leaderboard_result_reactions (
  program_block_leaderboard_result_id, user_id, created_at
) VALUES (sqlc.arg('result_id'), sqlc.arg('user_id'), sqlc.arg('created_at'))
ON CONFLICT (program_block_leaderboard_result_id, user_id) DO NOTHING;

-- name: RestoreLeaderboardReaction :exec
-- Puts a removed reaction back as it was: created_at stays, so no message counts it again.
UPDATE mentorix.program_block_leaderboard_result_reactions
SET removed_at = NULL
WHERE program_block_leaderboard_result_id = sqlc.arg('result_id') AND user_id = sqlc.arg('user_id')
  AND removed_at IS NOT NULL;

-- name: DeleteUnannouncedLeaderboardReaction :exec
-- since is where the window of the waiting message starts: an older reaction was in an
-- earlier message.
DELETE FROM mentorix.program_block_leaderboard_result_reactions
WHERE program_block_leaderboard_result_id = sqlc.arg('result_id') AND user_id = sqlc.arg('user_id')
  AND removed_at IS NULL
  AND created_at >= sqlc.arg('since')::timestamptz;

-- name: RemoveLeaderboardReaction :exec
UPDATE mentorix.program_block_leaderboard_result_reactions
SET removed_at = sqlc.arg('removed_at')::timestamptz
WHERE program_block_leaderboard_result_id = sqlc.arg('result_id') AND user_id = sqlc.arg('user_id')
  AND removed_at IS NULL;

-- name: GetLeaderboardReactionState :one
SELECT
  count(*)::int AS reactions_count,
  COALESCE(bool_or(user_id = sqlc.arg('user_id')::uuid), false)::boolean AS reacted_by_me
FROM mentorix.program_block_leaderboard_result_reactions
WHERE program_block_leaderboard_result_id = sqlc.arg('result_id')
  AND removed_at IS NULL;

-- name: SetLeaderboardResultReactionsNotifyAt :exec
-- modified_at stays: it is the time of the athlete's own change.
UPDATE mentorix.program_block_leaderboard_results
SET reactions_notify_at = sqlc.arg('notify_at')::timestamptz
WHERE id = sqlc.arg('id');

-- Trainer reads.

-- name: TrainerOwnsProgram :one
SELECT EXISTS (
  SELECT 1 FROM mentorix.programs
  WHERE id = $1 AND created_by = $2 AND deleted_at IS NULL
);

-- name: ListTrainerLeaderboards :many
-- The leaderboards of a program. Without leaderboard_id, a switched off one with no result
-- row is left out; asked for by id, it is still returned. The place comes from the
-- working tree and, when the block has left it, from the newest version that has it.
-- A leaderboard found in neither has an empty block type.
SELECT
  l.id,
  l.title,
  l.score_type,
  (l.disabled_at IS NULL)::boolean AS enabled,
  COALESCE(tree.block_type, saved.block_type, '')::text AS block_type,
  COALESCE(tree.week_number, saved.week_number, 0)::int AS week_number,
  COALESCE(tree.day_number, saved.day_number, 0)::int AS day_number
FROM mentorix.program_block_leaderboards l
LEFT JOIN LATERAL (
  SELECT b.block_type, b.sort_order, w.week_number, d.day_number
  FROM mentorix.program_week_day_blocks b
  JOIN mentorix.program_week_days d ON d.id = b.program_week_day_id
  JOIN mentorix.program_weeks w ON w.id = d.week_id
  WHERE d.program_id = l.program_id AND b.block_key = l.block_key
  LIMIT 1
) tree ON true
LEFT JOIN LATERAL (
  SELECT vb.block_type, vb.sort_order, vw.week_number, vd.day_number
  FROM mentorix.program_version_week_day_blocks vb
  JOIN mentorix.program_version_week_days vd ON vd.id = vb.program_version_week_day_id
  JOIN mentorix.program_version_weeks vw ON vw.id = vd.program_version_week_id
  JOIN mentorix.program_versions v ON v.id = vd.program_version_id
  WHERE v.program_id = l.program_id AND vb.block_key = l.block_key
  ORDER BY v.version_number DESC
  LIMIT 1
) saved ON true
WHERE l.program_id = sqlc.arg('program_id')
  AND (sqlc.narg('leaderboard_id')::uuid IS NULL OR l.id = sqlc.narg('leaderboard_id')::uuid)
  AND (
    sqlc.narg('leaderboard_id')::uuid IS NOT NULL
    OR l.disabled_at IS NULL
    OR EXISTS (
      SELECT 1 FROM mentorix.program_block_leaderboard_results r
      WHERE r.program_block_leaderboard_id = l.id
    )
  )
ORDER BY 6, 7, COALESCE(tree.sort_order, saved.sort_order), l.title, l.id;

-- name: ListFormerLeaderboardResults :many
-- Results of athletes who are not among the participants the caller has read.
SELECT
  r.client_user_id,
  u.display_name,
  u.avatar_file_path,
  COALESCE(ua.etag, '')::text AS avatar_etag,
  r.id AS result_id,
  r.time_sec,
  r.is_capped,
  r.rounds,
  r.reps,
  r.load_kg,
  r.distance_m,
  r.calories,
  r.note,
  r.created_at AS submitted_at,
  r.modified_at,
  rv.version_number,
  (SELECT count(*) FROM mentorix.program_block_leaderboard_result_reactions x
   WHERE x.program_block_leaderboard_result_id = r.id AND x.removed_at IS NULL)::int AS reactions_count,
  h.hidden_at,
  h.reason AS hidden_reason,
  h.edited_after_hidden
FROM mentorix.program_block_leaderboard_results r
JOIN mentorix.users u ON u.id = r.client_user_id
LEFT JOIN mentorix.user_avatars ua ON ua.user_id = u.id
LEFT JOIN mentorix.program_versions rv ON rv.id = r.program_version_id
LEFT JOIN mentorix.program_block_leaderboard_hidden_clients h
  ON h.program_block_leaderboard_id = r.program_block_leaderboard_id AND h.client_user_id = r.client_user_id
WHERE r.program_block_leaderboard_id = sqlc.arg('leaderboard_id')
  AND NOT (r.client_user_id = ANY(sqlc.arg('participant_ids')::uuid[]))
ORDER BY r.rank_value, r.created_at, r.id;

-- name: CountLeaderboardOutdatedAssignments :one
-- Active assignees whose version lacks the block. Clients the block is hidden from are
-- not counted: a newer version would not show it to them either.
SELECT count(*)
FROM mentorix.program_block_leaderboards l
JOIN mentorix.program_assignments pa ON pa.program_id = l.program_id AND pa.status = 'active'
JOIN mentorix.trainer_clients tc
  ON tc.trainer_id = pa.trainer_id AND tc.client_user_id = pa.client_user_id AND tc.status = 'active'
WHERE l.id = $1
  AND NOT EXISTS (
    SELECT 1
    FROM mentorix.program_version_week_day_blocks b
    JOIN mentorix.program_version_week_days d ON d.id = b.program_version_week_day_id
    WHERE d.program_version_id = pa.program_version_id AND b.block_key = l.block_key
  )
  AND (
    NOT EXISTS (
      SELECT 1 FROM mentorix.program_block_clients r
      WHERE r.program_id = l.program_id AND r.block_key = l.block_key
    )
    OR EXISTS (
      SELECT 1 FROM mentorix.program_block_clients r
      WHERE r.program_id = l.program_id AND r.block_key = l.block_key
        AND r.client_user_id = pa.client_user_id
    )
  );

-- Hiding. The transaction locks the trainer's and the athlete's user rows (key share, in id
-- order), then the leaderboard, then the result. The athlete's row comes before the result:
-- the hide's foreign key needs it, and an account deletion holds it while it takes the
-- result.

-- name: GetTrainerLeaderboardResult :one
-- A result in a program of the trainer's own that is not deleted, also on a leaderboard
-- that is off and of an athlete who no longer takes part.
SELECT r.program_block_leaderboard_id, r.client_user_id
FROM mentorix.program_block_leaderboard_results r
JOIN mentorix.program_block_leaderboards l ON l.id = r.program_block_leaderboard_id
JOIN mentorix.programs p ON p.id = l.program_id
WHERE r.id = sqlc.arg('result_id') AND p.created_by = sqlc.arg('trainer_user_id') AND p.deleted_at IS NULL;

-- name: LockLeaderboardResultForModeration :one
SELECT id
FROM mentorix.program_block_leaderboard_results
WHERE id = $1
FOR NO KEY UPDATE;

-- name: HideLeaderboardClient :exec
-- Hiding again replaces the reason and the time. The database clock dates it, after the locks.
INSERT INTO mentorix.program_block_leaderboard_hidden_clients (
  program_block_leaderboard_id, client_user_id, hidden_at, hidden_by, reason
) VALUES (
  sqlc.arg('leaderboard_id'), sqlc.arg('client_user_id'), clock_timestamp(), sqlc.arg('hidden_by'),
  sqlc.arg('reason')
)
ON CONFLICT (program_block_leaderboard_id, client_user_id) DO UPDATE SET
  hidden_at = EXCLUDED.hidden_at,
  hidden_by = EXCLUDED.hidden_by,
  reason = EXCLUDED.reason,
  edited_after_hidden = false;

-- name: UnhideLeaderboardClient :execrows
DELETE FROM mentorix.program_block_leaderboard_hidden_clients
WHERE program_block_leaderboard_id = sqlc.arg('leaderboard_id') AND client_user_id = sqlc.arg('client_user_id');

-- name: HideLeaderboardClientIfVisible :exec
-- The admin's hide without a reason: a hide that is already there stays as it is.
INSERT INTO mentorix.program_block_leaderboard_hidden_clients (
  program_block_leaderboard_id, client_user_id, hidden_at, hidden_by, reason
) VALUES (
  sqlc.arg('leaderboard_id'), sqlc.arg('client_user_id'), clock_timestamp(), sqlc.arg('hidden_by'), ''
)
ON CONFLICT (program_block_leaderboard_id, client_user_id) DO NOTHING;

-- name: MarkHiddenResultEdited :exec
-- Nothing to mark when the athlete is not hidden. Run under the leaderboard lock.
UPDATE mentorix.program_block_leaderboard_hidden_clients
SET edited_after_hidden = true
WHERE program_block_leaderboard_id = sqlc.arg('leaderboard_id') AND client_user_id = sqlc.arg('client_user_id');

-- Reports. A report's transaction locks the reporter's and the trainer's user rows (key
-- share, in id order), then the result. Resolving one locks the actor's and the reported
-- athlete's rows, then the leaderboard when it hides, then the result, then the report.

-- name: GetLeaderboardResultTrainer :one
SELECT p.created_by
FROM mentorix.program_block_leaderboard_results r
JOIN mentorix.program_block_leaderboards l ON l.id = r.program_block_leaderboard_id
JOIN mentorix.programs p ON p.id = l.program_id
WHERE r.id = $1;

-- name: GetOpenLeaderboardReport :one
SELECT id, reason, comment, created_at
FROM mentorix.program_block_leaderboard_result_reports
WHERE program_block_leaderboard_result_id = sqlc.arg('result_id')
  AND reporter_user_id = sqlc.arg('reporter_user_id')
  AND resolved_at IS NULL;

-- name: HasOpenLeaderboardResultReport :one
SELECT EXISTS (
  SELECT 1 FROM mentorix.program_block_leaderboard_result_reports
  WHERE program_block_leaderboard_result_id = $1 AND resolved_at IS NULL
);

-- name: InsertLeaderboardReport :one
-- Dated by the database clock after the lock: the queues are ordered by it.
INSERT INTO mentorix.program_block_leaderboard_result_reports (
  program_block_leaderboard_result_id, reporter_user_id, reason, comment, created_at
) VALUES (
  sqlc.arg('result_id'), sqlc.arg('reporter_user_id'), sqlc.arg('reason'), sqlc.arg('comment'), clock_timestamp()
)
RETURNING id, reason, comment, created_at;

-- name: CloseLeaderboardResultReports :exec
UPDATE mentorix.program_block_leaderboard_result_reports
SET resolved_at = clock_timestamp(), resolved_by = sqlc.arg('resolved_by')
WHERE program_block_leaderboard_result_id = sqlc.arg('result_id') AND resolved_at IS NULL;

-- name: CloseLeaderboardReport :exec
-- A closed report keeps its time and who closed it.
UPDATE mentorix.program_block_leaderboard_result_reports
SET resolved_at = clock_timestamp(), resolved_by = sqlc.arg('resolved_by')
WHERE id = sqlc.arg('id') AND resolved_at IS NULL;

-- name: GetLeaderboardReportTarget :one
-- A report in a program that is not deleted; with trainer_user_id, only in that trainer's.
SELECT r.id AS result_id, r.program_block_leaderboard_id, r.client_user_id
FROM mentorix.program_block_leaderboard_result_reports x
JOIN mentorix.program_block_leaderboard_results r ON r.id = x.program_block_leaderboard_result_id
JOIN mentorix.program_block_leaderboards l ON l.id = r.program_block_leaderboard_id
JOIN mentorix.programs p ON p.id = l.program_id
WHERE x.id = sqlc.arg('report_id') AND p.deleted_at IS NULL
  AND (sqlc.narg('trainer_user_id')::uuid IS NULL OR p.created_by = sqlc.narg('trainer_user_id')::uuid);

-- name: LockLeaderboardReport :one
-- resolved_at as committed by whoever held the row before.
SELECT resolved_at
FROM mentorix.program_block_leaderboard_result_reports
WHERE id = $1
FOR NO KEY UPDATE;

-- name: ListOpenLeaderboardReportsByBoard :many
-- The open reports on the results of the leaderboards, oldest first.
SELECT r.program_block_leaderboard_id AS leaderboard_id, x.program_block_leaderboard_result_id AS result_id,
  x.id, x.reason, x.comment, x.created_at, x.reporter_user_id, u.display_name AS reporter_display_name
FROM mentorix.program_block_leaderboard_result_reports x
JOIN mentorix.program_block_leaderboard_results r ON r.id = x.program_block_leaderboard_result_id
JOIN mentorix.users u ON u.id = x.reporter_user_id
WHERE r.program_block_leaderboard_id = ANY(sqlc.arg('leaderboard_ids')::uuid[])
  AND x.resolved_at IS NULL
ORDER BY x.created_at, x.id;

-- name: CountOpenLeaderboardReports :one
-- The admin queue: the same rows as ListOpenLeaderboardReports.
SELECT count(*)
FROM mentorix.program_block_leaderboard_result_reports x
JOIN mentorix.program_block_leaderboard_results r ON r.id = x.program_block_leaderboard_result_id
JOIN mentorix.program_block_leaderboards l ON l.id = r.program_block_leaderboard_id
JOIN mentorix.programs p ON p.id = l.program_id
WHERE x.resolved_at IS NULL AND p.deleted_at IS NULL;

-- name: ListOpenLeaderboardReports :many
SELECT
  x.id, x.reason, x.comment, x.created_at,
  x.reporter_user_id, reporter.display_name AS reporter_display_name,
  r.id AS result_id, r.time_sec, r.is_capped, r.rounds, r.reps, r.load_kg, r.distance_m, r.calories, r.note,
  h.hidden_at, h.reason AS hidden_reason,
  r.client_user_id, athlete.display_name, athlete.avatar_file_path, COALESCE(ua.etag, '')::text AS avatar_etag,
  l.id AS leaderboard_id, l.title, l.score_type,
  p.id AS program_id, p.name AS program_name, p.name_ru AS program_name_ru,
  p.created_by AS trainer_user_id, trainer.display_name AS trainer_display_name
FROM mentorix.program_block_leaderboard_result_reports x
JOIN mentorix.users reporter ON reporter.id = x.reporter_user_id
JOIN mentorix.program_block_leaderboard_results r ON r.id = x.program_block_leaderboard_result_id
JOIN mentorix.users athlete ON athlete.id = r.client_user_id
LEFT JOIN mentorix.user_avatars ua ON ua.user_id = athlete.id
LEFT JOIN mentorix.program_block_leaderboard_hidden_clients h
  ON h.program_block_leaderboard_id = r.program_block_leaderboard_id AND h.client_user_id = r.client_user_id
JOIN mentorix.program_block_leaderboards l ON l.id = r.program_block_leaderboard_id
JOIN mentorix.programs p ON p.id = l.program_id
JOIN mentorix.users trainer ON trainer.id = p.created_by
WHERE x.resolved_at IS NULL AND p.deleted_at IS NULL
ORDER BY x.created_at, x.id
LIMIT sqlc.arg('page_limit') OFFSET sqlc.arg('page_offset');
