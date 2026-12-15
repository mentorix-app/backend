-- Fail fast instead of queueing behind a long transaction and stalling every query after it
-- (the foreign key takes a lock on mentorix.users, the ALTER on mentorix.trainer_clients). If
-- this migration fails, the whole transaction rolls back and golang-migrate marks version 39
-- dirty. Recovery: `migrate force 38`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- The photo a user uploaded from the app, at most one per user. The service stores it already
-- cropped to a square, scaled and re-encoded as JPEG, so the CHECKs only pin the contract for
-- any other writer: the type, a 300 KiB ceiling, a positive size and a non-empty etag. The image goes with the account.
-- etag is the hex SHA-256 of the image; it drives conditional requests and the cache-busting
-- parameter of the photo URL.
CREATE TABLE mentorix.user_avatars (
  user_id      uuid        PRIMARY KEY REFERENCES mentorix.users (id) ON DELETE CASCADE,
  content_type text        NOT NULL,
  image        bytea       NOT NULL,
  width        integer     NOT NULL,
  height       integer     NOT NULL,
  etag         text        NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  modified_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT user_avatars_content_type_check CHECK (content_type = 'image/jpeg'),
  CONSTRAINT user_avatars_image_check CHECK (octet_length(image) BETWEEN 1 AND 307200),
  CONSTRAINT user_avatars_size_check CHECK (width > 0 AND height > 0),
  CONSTRAINT user_avatars_etag_check CHECK (etag <> '')
);

-- Whether the client shares health data with this trainer. Off until the client turns it on.
-- sharing_modified_at is set only when the value changes.
ALTER TABLE mentorix.trainer_clients
  ADD COLUMN shares_health boolean NOT NULL DEFAULT false,
  ADD COLUMN sharing_modified_at timestamptz NULL;
