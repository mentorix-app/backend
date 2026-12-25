SET LOCAL lock_timeout = '3s';

-- Drops every synced day. The phones still hold the source data and can send it again.
-- The drop takes an ACCESS EXCLUSIVE lock on mentorix.users (the foreign key) for the moment
-- of the commit, so sign-in and reads wait for it. lock_timeout caps the wait to get the lock.
DROP TABLE IF EXISTS mentorix.client_health_daily_metrics;
