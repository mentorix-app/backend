-- Fail fast instead of queueing behind a long transaction and stalling every write to users
-- and programs after it (the foreign keys take locks that block writes, not reads). If this
-- migration fails, the whole transaction rolls back and golang-migrate marks version 42
-- dirty. Recovery: `migrate force 41`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- The leaderboard ("Arena") of one program block, keyed by block_key so that it holds on
-- every version that carries the block. disabled_at set means the trainer switched it off.
CREATE TABLE mentorix.program_block_leaderboards (
  id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  program_id  uuid        NOT NULL REFERENCES mentorix.programs (id) ON DELETE CASCADE,
  block_key   uuid        NOT NULL,
  title       text        NOT NULL,
  score_type  text        NOT NULL,
  disabled_at timestamptz NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  created_by  uuid        NOT NULL REFERENCES mentorix.users (id),
  modified_at timestamptz NOT NULL DEFAULT now(),
  modified_by uuid        NOT NULL REFERENCES mentorix.users (id),
  CONSTRAINT program_block_leaderboards_program_id_block_key_uniq UNIQUE (program_id, block_key),
  CONSTRAINT program_block_leaderboards_score_type_check
    CHECK (score_type IN ('time', 'rounds_reps', 'reps', 'load_kg', 'distance_m', 'calories'))
);

-- One result per athlete. Which columns a score type fills and their ranges are checked by
-- the application. rank_value is the sort key: the lower, the better.
CREATE TABLE mentorix.program_block_leaderboard_results (
  id                           uuid         PRIMARY KEY DEFAULT gen_random_uuid(),
  program_block_leaderboard_id uuid         NOT NULL
    REFERENCES mentorix.program_block_leaderboards (id) ON DELETE CASCADE,
  client_user_id               uuid         NOT NULL REFERENCES mentorix.users (id) ON DELETE CASCADE,
  -- NULL once the version the result was entered on is purged.
  program_version_id           uuid         NULL REFERENCES mentorix.program_versions (id) ON DELETE SET NULL,
  time_sec                     integer      NULL,
  is_capped                    boolean      NOT NULL DEFAULT false,
  rounds                       integer      NULL,
  reps                         integer      NULL,
  load_kg                      numeric(6,2) NULL,
  distance_m                   integer      NULL,
  calories                     integer      NULL,
  rank_value                   numeric      NOT NULL,
  note                         text         NOT NULL DEFAULT '',
  created_at                   timestamptz  NOT NULL DEFAULT now(),
  modified_at                  timestamptz  NOT NULL DEFAULT now(),
  CONSTRAINT program_block_leaderboard_results_leaderboard_client_uniq
    UNIQUE (program_block_leaderboard_id, client_user_id)
);

-- The cascade from users and the SET NULL of a version purge.
CREATE INDEX program_block_leaderboard_results_client_user_id_idx
  ON mentorix.program_block_leaderboard_results (client_user_id);
CREATE INDEX program_block_leaderboard_results_program_version_id_idx
  ON mentorix.program_block_leaderboard_results (program_version_id);

-- Who takes part in a leaderboard: an active link with the trainer, an active assignment
-- to the program, the program not deleted, the block in the assigned version, and either
-- no visibility rule for the block or a rule for this client. Every read and write of the
-- Arena takes participants from here; program.FilterDetailForClient applies the same
-- visibility rule to the program itself. A switched off leaderboard has participants too,
-- the trainer sees them.
CREATE VIEW mentorix.program_block_leaderboard_participants AS
SELECT
  l.id AS program_block_leaderboard_id,
  pa.client_user_id,
  pa.trainer_id,
  pa.program_id,
  pa.program_version_id,
  b.id AS program_version_week_day_block_id,
  b.sort_order AS block_sort_order,
  w.week_number,
  d.day_number,
  d.day_key
FROM mentorix.program_block_leaderboards l
JOIN mentorix.programs p ON p.id = l.program_id AND p.deleted_at IS NULL
JOIN mentorix.program_assignments pa ON pa.program_id = l.program_id AND pa.status = 'active'
JOIN mentorix.trainer_clients tc
  ON tc.trainer_id = pa.trainer_id AND tc.client_user_id = pa.client_user_id AND tc.status = 'active'
JOIN mentorix.program_version_weeks w ON w.program_version_id = pa.program_version_id
JOIN mentorix.program_version_week_days d ON d.program_version_week_id = w.id
JOIN mentorix.program_version_week_day_blocks b
  ON b.program_version_week_day_id = d.id AND b.block_key = l.block_key
WHERE NOT EXISTS (
    SELECT 1 FROM mentorix.program_block_clients r
    WHERE r.program_id = l.program_id AND r.block_key = l.block_key
  )
  OR EXISTS (
    SELECT 1 FROM mentorix.program_block_clients r
    WHERE r.program_id = l.program_id AND r.block_key = l.block_key
      AND r.client_user_id = pa.client_user_id
  );
