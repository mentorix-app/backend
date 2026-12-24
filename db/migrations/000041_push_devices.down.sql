SET LOCAL lock_timeout = '3s';

-- Deploy the previous code first: the current one reads and writes the table.
-- Drops every device registration. The apps register again when they are next opened.
DROP TABLE IF EXISTS mentorix.user_push_devices;

-- The old CHECK does not know 'push'.
UPDATE mentorix.notification_outbox SET channel = NULL WHERE channel = 'push';
ALTER TABLE mentorix.notification_outbox DROP CONSTRAINT notification_outbox_channel_check;
ALTER TABLE mentorix.notification_outbox
  ADD CONSTRAINT notification_outbox_channel_check CHECK (channel IS NULL OR channel IN ('telegram'));
