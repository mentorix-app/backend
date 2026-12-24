SET LOCAL lock_timeout = '3s';

-- Deploy the previous code first. Drops every reaction, and the leaderboard notifications
-- sent or waiting: the previous code cannot render them and its CHECK refuses them.
DELETE FROM mentorix.notification_outbox
WHERE event_type IN ('leaderboard_new', 'leaderboard_overtaken', 'leaderboard_reactions');

ALTER TABLE mentorix.notification_outbox
  DROP CONSTRAINT notification_outbox_event_type_check,
  ADD CONSTRAINT notification_outbox_event_type_check
    CHECK (event_type IN ('program_assigned', 'program_synced', 'trainer_reply'));

ALTER TABLE mentorix.program_block_leaderboard_results
  DROP COLUMN reactions_notify_at;

DROP TABLE IF EXISTS mentorix.program_block_leaderboard_result_reactions;
