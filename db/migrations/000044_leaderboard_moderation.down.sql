SET LOCAL lock_timeout = '3s';

-- Deploy the previous code first. Drops every hide, so hidden results rank again, every
-- report, and the report notifications sent or waiting: the previous code cannot render
-- them and its CHECK refuses them.
-- The tables go first: their drop locks users, which an account deletion takes before the outbox.
DROP TABLE IF EXISTS mentorix.program_block_leaderboard_result_reports;
DROP TABLE IF EXISTS mentorix.program_block_leaderboard_hidden_clients;

DELETE FROM mentorix.notification_outbox
WHERE event_type = 'leaderboard_reported';

ALTER TABLE mentorix.notification_outbox
  DROP CONSTRAINT notification_outbox_event_type_check,
  ADD CONSTRAINT notification_outbox_event_type_check CHECK (event_type IN (
    'program_assigned', 'program_synced', 'trainer_reply',
    'leaderboard_new', 'leaderboard_overtaken', 'leaderboard_reactions'
  ));
