-- Fail fast instead of queueing behind a long transaction and stalling every write to users
-- after it (both foreign keys take a lock on mentorix.users that blocks writes, not reads). If this migration fails, the whole
-- transaction rolls back and golang-migrate marks version 40 dirty. Recovery:
-- `migrate force 39`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- Which notification categories a user wants. No row means every category is on.
CREATE TABLE mentorix.user_notification_settings (
  user_id               uuid        PRIMARY KEY REFERENCES mentorix.users (id) ON DELETE CASCADE,
  trainer_replies       boolean     NOT NULL DEFAULT true,
  program_updates       boolean     NOT NULL DEFAULT true,
  leaderboard_new       boolean     NOT NULL DEFAULT true,
  leaderboard_overtaken boolean     NOT NULL DEFAULT true,
  leaderboard_reactions boolean     NOT NULL DEFAULT true,
  modified_at           timestamptz NOT NULL DEFAULT now()
);

-- Notifications waiting to be sent, written in the transaction of the change that caused
-- them. payload and last_error hold ids and reason codes only: no message text, names,
-- results, comments, tokens or chat ids. next_attempt_at of a claimed row is the end of its
-- lease. Finished rows are deleted by the sender after the retention period.
CREATE TABLE mentorix.notification_outbox (
  id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id         uuid        NOT NULL REFERENCES mentorix.users (id) ON DELETE CASCADE,
  event_type      text        NOT NULL,
  payload         jsonb       NOT NULL,
  dedupe_key      text        NULL,
  status          text        NOT NULL DEFAULT 'pending',
  channel         text        NULL,
  attempts        integer     NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL DEFAULT now(),
  last_error      text        NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  sent_at         timestamptz NULL,
  CONSTRAINT notification_outbox_dedupe_key_uniq UNIQUE (dedupe_key),
  CONSTRAINT notification_outbox_event_type_check
    CHECK (event_type IN ('program_assigned', 'program_synced', 'trainer_reply')),
  CONSTRAINT notification_outbox_channel_check CHECK (channel IS NULL OR channel IN ('telegram')),
  CONSTRAINT notification_outbox_status_check
    CHECK (status IN ('pending', 'sent', 'skipped', 'failed'))
);

-- The claim and the expiry look only at pending rows.
CREATE INDEX notification_outbox_next_attempt_at_created_at_idx
  ON mentorix.notification_outbox (next_attempt_at, created_at) WHERE status = 'pending';
-- The cascade from users and the Telegram link merge.
CREATE INDEX notification_outbox_user_id_idx ON mentorix.notification_outbox (user_id);
-- Pruning of finished rows.
CREATE INDEX notification_outbox_created_at_idx
  ON mentorix.notification_outbox (created_at) WHERE status <> 'pending';
