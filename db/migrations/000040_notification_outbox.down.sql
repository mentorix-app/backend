SET LOCAL lock_timeout = '3s';

-- Deploy the previous code first: the current one writes to these tables on every
-- assignment, sync and trainer reply, and those requests would fail.
-- Drops every unsent notification and every notification setting: there is no copy
-- elsewhere. All categories are on again for everyone.
DROP TABLE IF EXISTS mentorix.notification_outbox;
DROP TABLE IF EXISTS mentorix.user_notification_settings;
