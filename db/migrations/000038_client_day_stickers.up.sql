-- Fail fast instead of queueing behind a long transaction and stalling every query after it
-- (the foreign key takes a lock on mentorix.users). If this migration fails, the whole
-- transaction rolls back and golang-migrate marks version 38 dirty. Recovery:
-- `migrate force 37`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- A sticker is a short note a user pins to one calendar day in the app. It is the user's own
-- data: only the author reads it, and it goes with the account (ON DELETE CASCADE).
-- icon and color are checked in the application, not here, so a new icon or color needs no
-- migration. The text is stored already trimmed; the CHECK keeps the same bounds for any writer.
CREATE TABLE mentorix.client_day_stickers (
  user_id      uuid        NOT NULL REFERENCES mentorix.users (id) ON DELETE CASCADE,
  sticker_date date        NOT NULL,
  icon         text        NOT NULL,
  color        text        NOT NULL,
  text         text        NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  modified_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, sticker_date),
  CONSTRAINT client_day_stickers_text_check CHECK (
    char_length(btrim(text, E' \t\r\n')) BETWEEN 1 AND 200
  )
);
