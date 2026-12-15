SET LOCAL lock_timeout = '3s';

-- Drops every uploaded photo and every sharing choice: there is no copy elsewhere. Users fall
-- back to the Telegram photo (users.avatar_file_path) and sharing is off again.
ALTER TABLE mentorix.trainer_clients
  DROP COLUMN IF EXISTS sharing_modified_at,
  DROP COLUMN IF EXISTS shares_health;

DROP TABLE IF EXISTS mentorix.user_avatars;
