-- Fail fast instead of queueing behind a long transaction and stalling every write to users
-- after it (the foreign key takes a lock on mentorix.users that blocks writes, not reads). If
-- this migration fails, the whole transaction rolls back and golang-migrate marks version 41
-- dirty. Recovery: `migrate force 40`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- The iPhones that get push notifications, one row per app installation. A phone that signs
-- in to another account moves its row there. push_token is the APNs device token in lower
-- case hex; it is never logged. last_seen_at is the last registration by the app.
CREATE TABLE mentorix.user_push_devices (
  id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id          uuid        NOT NULL REFERENCES mentorix.users (id) ON DELETE CASCADE,
  installation_id  uuid        NOT NULL,
  platform         text        NOT NULL,
  apns_environment text        NOT NULL,
  push_token       text        NOT NULL,
  app_version      text        NOT NULL DEFAULT '',
  locale           text        NOT NULL DEFAULT 'ru',
  created_at       timestamptz NOT NULL DEFAULT now(),
  last_seen_at     timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT user_push_devices_installation_id_uniq UNIQUE (installation_id),
  -- One phone belongs to one user.
  CONSTRAINT user_push_devices_push_token_apns_environment_uniq UNIQUE (push_token, apns_environment),
  CONSTRAINT user_push_devices_platform_check CHECK (platform IN ('ios')),
  CONSTRAINT user_push_devices_apns_environment_check CHECK (apns_environment IN ('sandbox', 'production'))
);

CREATE INDEX user_push_devices_user_id_idx ON mentorix.user_push_devices (user_id);

ALTER TABLE mentorix.notification_outbox DROP CONSTRAINT notification_outbox_channel_check;
ALTER TABLE mentorix.notification_outbox
  ADD CONSTRAINT notification_outbox_channel_check CHECK (channel IS NULL OR channel IN ('telegram', 'push'));
