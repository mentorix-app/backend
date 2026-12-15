-- name: InsertTrainerInvite :one
INSERT INTO mentorix.trainer_invites (trainer_id, token, expires_at)
VALUES ($1, $2, $3)
RETURNING *;

-- name: DeleteStaleTrainerInvitesByTrainerID :execrows
DELETE FROM mentorix.trainer_invites
WHERE trainer_id = $1
  AND (
    (consumed_at IS NULL AND expires_at < now())
    OR (consumed_at IS NOT NULL AND consumed_at < now() - interval '7 days')
  );

-- name: PurgeStaleTrainerInvites :execrows
DELETE FROM mentorix.trainer_invites
WHERE (consumed_at IS NULL AND expires_at < now())
   OR (consumed_at IS NOT NULL AND consumed_at < now() - interval '7 days');

-- name: DeleteTrainerInvitesConsumedByUser :execrows
-- consumed_by cannot become NULL on a consumed invite (trainer_invites_consumed_check),
-- so the foreign key's SET NULL fails; these rows go before the user does.
DELETE FROM mentorix.trainer_invites
WHERE consumed_by = $1;

-- name: GetTrainerInviteByTokenForUpdate :one
SELECT *
FROM mentorix.trainer_invites
WHERE token = $1
FOR UPDATE;

-- name: ConsumeTrainerInvite :execrows
UPDATE mentorix.trainer_invites
SET consumed_at = $2,
    consumed_by = $3
WHERE id = $1
  AND consumed_at IS NULL;

-- name: InsertTrainerClient :exec
INSERT INTO mentorix.trainer_clients (trainer_id, client_user_id, status)
VALUES ($1, $2, 'active')
ON CONFLICT (trainer_id, client_user_id) DO NOTHING;

-- name: GetTrainerClient :one
SELECT trainer_id, client_user_id, status, blocked_at, created_at
FROM mentorix.trainer_clients
WHERE trainer_id = $1
  AND client_user_id = $2;

-- name: CountTrainerClients :one
SELECT COUNT(*)::int AS total
FROM mentorix.trainer_clients tc
INNER JOIN mentorix.users u ON u.id = tc.client_user_id
WHERE tc.trainer_id = $1
  AND (
    sqlc.narg('q_pattern')::text IS NULL
    OR u.display_name ILIKE sqlc.narg('q_pattern') ESCAPE '\'
  );

-- name: ListTrainerClients :many
SELECT
  tc.client_user_id,
  t.user_id AS trainer_user_id,
  tu.display_name AS trainer_display_name,
  tc.status,
  tc.created_at,
  u.display_name,
  u.avatar_file_path,
  COALESCE(ua.etag, '')::text AS avatar_etag,
  (
    SELECT MAX(cwc.completed_at)
    FROM mentorix.client_workout_completions cwc
    WHERE cwc.client_user_id = tc.client_user_id
      AND cwc.trainer_id = tc.trainer_id
  ) AS last_active_at,
  pa.id AS assignment_id,
  pa.program_id,
  pa.program_version_id,
  pa.status AS assignment_status,
  pa.assigned_at,
  pv.name AS program_name,
  pv.name_ru AS program_name_ru,
  COALESCE(
    CASE
      WHEN pa.id IS NULL THEN NULL
      ELSE (
        pa.program_version_id IS DISTINCT FROM (
          SELECT lpv.id
          FROM mentorix.program_versions lpv
          WHERE lpv.program_id = pa.program_id
          ORDER BY lpv.version_number DESC
          LIMIT 1
        )
      )::boolean
    END,
    false
  )::boolean AS is_behind_latest
FROM mentorix.trainer_clients tc
INNER JOIN mentorix.trainers t ON t.id = tc.trainer_id
INNER JOIN mentorix.users tu ON tu.id = t.user_id
INNER JOIN mentorix.users u ON u.id = tc.client_user_id
LEFT JOIN mentorix.user_avatars ua ON ua.user_id = u.id
LEFT JOIN mentorix.program_assignments pa
  ON pa.trainer_id = tc.trainer_id
  AND pa.client_user_id = tc.client_user_id
  AND pa.status = 'active'
LEFT JOIN mentorix.program_versions pv ON pv.id = pa.program_version_id
WHERE tc.trainer_id = $1
  AND (
    sqlc.narg('q_pattern')::text IS NULL
    OR u.display_name ILIKE sqlc.narg('q_pattern') ESCAPE '\'
  )
ORDER BY
  CASE WHEN sqlc.arg('sort_by') = 'display_name' AND sqlc.arg('sort_order') = 'asc' THEN u.display_name END ASC NULLS LAST,
  CASE WHEN sqlc.arg('sort_by') = 'display_name' AND sqlc.arg('sort_order') = 'desc' THEN u.display_name END DESC NULLS LAST,
  CASE WHEN sqlc.arg('sort_by') = 'linked_at' AND sqlc.arg('sort_order') = 'asc' THEN tc.created_at END ASC NULLS LAST,
  CASE WHEN sqlc.arg('sort_by') = 'linked_at' AND sqlc.arg('sort_order') = 'desc' THEN tc.created_at END DESC NULLS LAST,
  tc.client_user_id ASC
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: CountAllTrainerClients :one
SELECT COUNT(DISTINCT tc.client_user_id)::int AS total
FROM mentorix.trainer_clients tc
INNER JOIN mentorix.users u ON u.id = tc.client_user_id
WHERE (
  sqlc.narg('q_pattern')::text IS NULL
  OR u.display_name ILIKE sqlc.narg('q_pattern') ESCAPE '\'
);

-- name: ListAllTrainerClients :many
WITH ranked_link AS (
  SELECT DISTINCT ON (tc.client_user_id)
    tc.client_user_id,
    tc.trainer_id,
    tc.status,
    tc.created_at
  FROM mentorix.trainer_clients tc
  ORDER BY
    tc.client_user_id,
    CASE
      WHEN sqlc.narg('prefer_trainer_id')::uuid IS NOT NULL
        AND tc.trainer_id = sqlc.narg('prefer_trainer_id')::uuid
      THEN 0
      ELSE 1
    END,
    tc.created_at DESC
)
SELECT
  rl.client_user_id,
  t.user_id AS trainer_user_id,
  tu.display_name AS trainer_display_name,
  rl.status,
  rl.created_at,
  u.display_name,
  u.avatar_file_path,
  COALESCE(ua.etag, '')::text AS avatar_etag,
  (
    SELECT MAX(cwc.completed_at)
    FROM mentorix.client_workout_completions cwc
    WHERE cwc.client_user_id = rl.client_user_id
      AND cwc.trainer_id = rl.trainer_id
  ) AS last_active_at,
  pa.id AS assignment_id,
  pa.program_id,
  pa.program_version_id,
  pa.status AS assignment_status,
  pa.assigned_at,
  pv.name AS program_name,
  pv.name_ru AS program_name_ru,
  COALESCE(
    CASE
      WHEN pa.id IS NULL THEN NULL
      ELSE (
        pa.program_version_id IS DISTINCT FROM (
          SELECT lpv.id
          FROM mentorix.program_versions lpv
          WHERE lpv.program_id = pa.program_id
          ORDER BY lpv.version_number DESC
          LIMIT 1
        )
      )::boolean
    END,
    false
  )::boolean AS is_behind_latest
FROM ranked_link rl
INNER JOIN mentorix.trainers t ON t.id = rl.trainer_id
INNER JOIN mentorix.users tu ON tu.id = t.user_id
INNER JOIN mentorix.users u ON u.id = rl.client_user_id
LEFT JOIN mentorix.user_avatars ua ON ua.user_id = u.id
LEFT JOIN mentorix.program_assignments pa
  ON pa.trainer_id = rl.trainer_id
  AND pa.client_user_id = rl.client_user_id
  AND pa.status = 'active'
LEFT JOIN mentorix.program_versions pv ON pv.id = pa.program_version_id
WHERE (
  sqlc.narg('q_pattern')::text IS NULL
  OR u.display_name ILIKE sqlc.narg('q_pattern') ESCAPE '\'
)
ORDER BY
  CASE WHEN sqlc.arg('sort_by') = 'display_name' AND sqlc.arg('sort_order') = 'asc' THEN u.display_name END ASC NULLS LAST,
  CASE WHEN sqlc.arg('sort_by') = 'display_name' AND sqlc.arg('sort_order') = 'desc' THEN u.display_name END DESC NULLS LAST,
  CASE WHEN sqlc.arg('sort_by') = 'linked_at' AND sqlc.arg('sort_order') = 'asc' THEN rl.created_at END ASC NULLS LAST,
  CASE WHEN sqlc.arg('sort_by') = 'linked_at' AND sqlc.arg('sort_order') = 'desc' THEN rl.created_at END DESC NULLS LAST,
  rl.client_user_id ASC
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: ListActiveTrainersByClient :many
SELECT
  tc.trainer_id,
  t.user_id AS trainer_user_id,
  tu.display_name AS trainer_display_name,
  tu.avatar_file_path,
  COALESCE(tua.etag, '')::text AS avatar_etag,
  tc.shares_health,
  tc.created_at
FROM mentorix.trainer_clients tc
INNER JOIN mentorix.trainers t ON t.id = tc.trainer_id
INNER JOIN mentorix.users tu ON tu.id = t.user_id
LEFT JOIN mentorix.user_avatars tua ON tua.user_id = tu.id
WHERE tc.client_user_id = $1
  AND tc.status = 'active'
ORDER BY tc.created_at DESC, tc.trainer_id ASC;

-- name: GetAuthIdentityUserID :one
SELECT user_id
FROM mentorix.auth_identities
WHERE provider = $1
  AND subject = $2;

-- name: GetTrainerUserDisplayName :one
SELECT u.display_name
FROM mentorix.trainers t
INNER JOIN mentorix.users u ON u.id = t.user_id
WHERE t.id = $1;

-- name: GetTrainerUserID :one
SELECT user_id
FROM mentorix.trainers
WHERE id = $1;

-- name: SetTrainerClientSharesHealth :one
-- Changes the sharing of an active link. sharing_modified_at moves only when the value changes.
-- In SET, shares_health on the right is the value before the update.
UPDATE mentorix.trainer_clients
SET shares_health = sqlc.arg('shares_health')::boolean,
    sharing_modified_at = CASE
      WHEN shares_health IS DISTINCT FROM sqlc.arg('shares_health')::boolean THEN now()
      ELSE sharing_modified_at
    END
WHERE trainer_id = sqlc.arg('trainer_id')
  AND client_user_id = sqlc.arg('client_user_id')
  AND status = 'active'
RETURNING shares_health;
