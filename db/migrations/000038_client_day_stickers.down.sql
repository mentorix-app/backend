SET LOCAL lock_timeout = '3s';

-- Drops every sticker: the table holds only user-written notes with no copy elsewhere.
DROP TABLE IF EXISTS mentorix.client_day_stickers;
