-- Fail fast instead of queueing behind a long transaction and stalling every write to users,
-- results and notifications after it (the foreign keys and the ALTER take locks that block
-- writes). If this migration fails, the whole transaction rolls back and golang-migrate marks
-- version 44 dirty. Recovery: `migrate force 43`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- A result the trainer took off the ranking. The hide is the athlete's on the leaderboard
-- and not the result's, so deleting the result and entering it again does not lift it.
-- hidden_by is cleared with the account that hid, so no CHECK pairs it with hidden_at.
CREATE TABLE mentorix.program_block_leaderboard_hidden_clients (
  id                           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  program_block_leaderboard_id uuid        NOT NULL,
  client_user_id               uuid        NOT NULL,
  hidden_at                    timestamptz NOT NULL,
  hidden_by                    uuid        NULL,
  reason                       text        NOT NULL,
  -- The athlete changed or re-entered the result since hidden_at.
  edited_after_hidden          boolean     NOT NULL DEFAULT false,
  -- Named: the generated names are cut at 63 bytes.
  CONSTRAINT program_block_leaderboard_hidden_clients_board_id_fkey
    FOREIGN KEY (program_block_leaderboard_id)
    REFERENCES mentorix.program_block_leaderboards (id) ON DELETE CASCADE,
  CONSTRAINT program_block_leaderboard_hidden_clients_client_user_id_fkey
    FOREIGN KEY (client_user_id) REFERENCES mentorix.users (id) ON DELETE CASCADE,
  CONSTRAINT program_block_leaderboard_hidden_clients_hidden_by_fkey
    FOREIGN KEY (hidden_by) REFERENCES mentorix.users (id) ON DELETE SET NULL,
  CONSTRAINT program_block_leaderboard_hidden_clients_board_client_uniq
    UNIQUE (program_block_leaderboard_id, client_user_id)
);

-- The cascades from users. The unique constraint already leads with the leaderboard.
CREATE INDEX program_block_leaderboard_hidden_clients_client_user_id_idx
  ON mentorix.program_block_leaderboard_hidden_clients (client_user_id);
CREATE INDEX program_block_leaderboard_hidden_clients_hidden_by_idx
  ON mentorix.program_block_leaderboard_hidden_clients (hidden_by);

-- A report of an athlete on the result of another; open while resolved_at is NULL. It goes
-- with the result and with the reporter. resolved_by is cleared with the account that
-- closed it, so no CHECK pairs it with resolved_at.
CREATE TABLE mentorix.program_block_leaderboard_result_reports (
  id                                  uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  program_block_leaderboard_result_id uuid        NOT NULL,
  reporter_user_id                    uuid        NOT NULL,
  reason                              text        NOT NULL,
  comment                             text        NOT NULL DEFAULT '',
  created_at                          timestamptz NOT NULL DEFAULT now(),
  resolved_at                         timestamptz NULL,
  resolved_by                         uuid        NULL,
  CONSTRAINT program_block_leaderboard_result_reports_result_id_fkey
    FOREIGN KEY (program_block_leaderboard_result_id)
    REFERENCES mentorix.program_block_leaderboard_results (id) ON DELETE CASCADE,
  CONSTRAINT program_block_leaderboard_result_reports_reporter_user_id_fkey
    FOREIGN KEY (reporter_user_id) REFERENCES mentorix.users (id) ON DELETE CASCADE,
  CONSTRAINT program_block_leaderboard_result_reports_resolved_by_fkey
    FOREIGN KEY (resolved_by) REFERENCES mentorix.users (id) ON DELETE SET NULL,
  CONSTRAINT program_block_leaderboard_result_reports_reason_check
    CHECK (reason IN ('inappropriate_name', 'inappropriate_avatar', 'fake_result', 'other'))
);

-- One open report of an athlete on a result.
CREATE UNIQUE INDEX program_block_leaderboard_result_reports_open_reporter_uniq
  ON mentorix.program_block_leaderboard_result_reports (program_block_leaderboard_result_id, reporter_user_id)
  WHERE resolved_at IS NULL;
-- The cascades from results and users.
CREATE INDEX program_block_leaderboard_result_reports_result_id_idx
  ON mentorix.program_block_leaderboard_result_reports (program_block_leaderboard_result_id);
CREATE INDEX program_block_leaderboard_result_reports_reporter_user_id_idx
  ON mentorix.program_block_leaderboard_result_reports (reporter_user_id);
CREATE INDEX program_block_leaderboard_result_reports_resolved_by_idx
  ON mentorix.program_block_leaderboard_result_reports (resolved_by);
-- The admin queue: open reports, oldest first.
CREATE INDEX program_block_leaderboard_result_reports_open_created_at_idx
  ON mentorix.program_block_leaderboard_result_reports (created_at)
  WHERE resolved_at IS NULL;

ALTER TABLE mentorix.notification_outbox
  DROP CONSTRAINT notification_outbox_event_type_check,
  ADD CONSTRAINT notification_outbox_event_type_check CHECK (event_type IN (
    'program_assigned', 'program_synced', 'trainer_reply',
    'leaderboard_new', 'leaderboard_overtaken', 'leaderboard_reactions', 'leaderboard_reported'
  ));
