-- Fail fast instead of queueing behind a long transaction and stalling every write to users,
-- results and notifications after it (the foreign keys and the ALTERs take locks that block
-- writes). If this migration fails, the whole transaction rolls back and golang-migrate marks
-- version 43 dirty. Recovery: `migrate force 42`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- One reaction of an athlete on the result of another. It goes with the result and with the
-- account. removed_at marks one that was taken back after its message was due: the row
-- stays, so that putting it again is not told again.
CREATE TABLE mentorix.program_block_leaderboard_result_reactions (
  id                                  uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  program_block_leaderboard_result_id uuid        NOT NULL,
  user_id                             uuid        NOT NULL REFERENCES mentorix.users (id) ON DELETE CASCADE,
  reaction_type                       text        NOT NULL DEFAULT 'fire',
  created_at                          timestamptz NOT NULL DEFAULT now(),
  removed_at                          timestamptz NULL,
  -- Named: the generated name is cut at 63 bytes.
  CONSTRAINT program_block_leaderboard_result_reactions_result_id_fkey
    FOREIGN KEY (program_block_leaderboard_result_id)
    REFERENCES mentorix.program_block_leaderboard_results (id) ON DELETE CASCADE,
  CONSTRAINT program_block_leaderboard_result_reactions_result_user_uniq
    UNIQUE (program_block_leaderboard_result_id, user_id),
  CONSTRAINT program_block_leaderboard_result_reactions_reaction_type_check
    CHECK (reaction_type IN ('fire'))
);

-- The cascade from users. The unique constraint already leads with the result.
CREATE INDEX program_block_leaderboard_result_reactions_user_id_idx
  ON mentorix.program_block_leaderboard_result_reactions (user_id);

-- When the last message about reactions on this result was or is due; NULL before the first.
ALTER TABLE mentorix.program_block_leaderboard_results
  ADD COLUMN reactions_notify_at timestamptz NULL;

ALTER TABLE mentorix.notification_outbox
  DROP CONSTRAINT notification_outbox_event_type_check,
  ADD CONSTRAINT notification_outbox_event_type_check CHECK (event_type IN (
    'program_assigned', 'program_synced', 'trainer_reply',
    'leaderboard_new', 'leaderboard_overtaken', 'leaderboard_reactions'
  ));
