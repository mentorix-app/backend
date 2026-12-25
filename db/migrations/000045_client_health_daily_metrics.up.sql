-- Fail fast instead of queueing behind a long transaction and stalling every query after it
-- (the foreign key takes a lock on mentorix.users). If this migration fails, the whole
-- transaction rolls back and golang-migrate marks version 45 dirty. Recovery:
-- `migrate force 44`, fix the cause, redeploy.
SET LOCAL lock_timeout = '3s';

-- One row of totals per user and calendar day, as the app read them from Apple Health or
-- Health Connect. A NULL metric means no data; a day with no data at all has no row. The rows
-- go with the account (ON DELETE CASCADE). The primary key serves every read.
CREATE TABLE mentorix.client_health_daily_metrics (
  client_user_id     uuid         NOT NULL REFERENCES mentorix.users (id) ON DELETE CASCADE,
  metric_date        date         NOT NULL,
  steps              integer,
  active_energy_kcal integer,
  resting_heart_rate integer,
  avg_heart_rate     integer,
  sleep_minutes      integer,
  body_weight_kg     numeric(5,2),
  source             text         NOT NULL,
  synced_at          timestamptz  NOT NULL DEFAULT now(),
  PRIMARY KEY (client_user_id, metric_date),
  CONSTRAINT client_health_daily_metrics_steps_check CHECK (steps BETWEEN 0 AND 200000),
  CONSTRAINT client_health_daily_metrics_active_energy_kcal_check CHECK (active_energy_kcal BETWEEN 0 AND 20000),
  CONSTRAINT client_health_daily_metrics_resting_heart_rate_check CHECK (resting_heart_rate BETWEEN 20 AND 250),
  CONSTRAINT client_health_daily_metrics_avg_heart_rate_check CHECK (avg_heart_rate BETWEEN 20 AND 250),
  CONSTRAINT client_health_daily_metrics_sleep_minutes_check CHECK (sleep_minutes BETWEEN 0 AND 1440),
  CONSTRAINT client_health_daily_metrics_body_weight_kg_check CHECK (body_weight_kg BETWEEN 20 AND 400),
  CONSTRAINT client_health_daily_metrics_source_check CHECK (source IN ('ios_healthkit', 'android_health_connect')),
  CONSTRAINT client_health_daily_metrics_has_metric_check CHECK (
    num_nonnulls(steps, active_energy_kcal, resting_heart_rate, avg_heart_rate, sleep_minutes, body_weight_kg) > 0
  )
);
