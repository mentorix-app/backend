-- Health: the daily totals a user's phone syncs. Every query is scoped by that user.

-- name: LockClientHealthUser :one
-- Writes of one user run one after another, and after or before the account's deletion, which
-- takes FOR UPDATE on the same row first. NO KEY UPDATE leaves foreign key checks of other
-- tables free to proceed.
SELECT id
FROM mentorix.users
WHERE id = $1
FOR NO KEY UPDATE;

-- name: ListClientHealthDays :many
SELECT client_user_id, metric_date, steps, active_energy_kcal, resting_heart_rate, avg_heart_rate,
       sleep_minutes, body_weight_kg, source, synced_at
FROM mentorix.client_health_daily_metrics
WHERE client_user_id = $1
  AND metric_date BETWEEN sqlc.arg(from_date)::date AND sqlc.arg(to_date)::date
ORDER BY metric_date ASC;

-- name: UpsertClientHealthDays :exec
-- days is a JSON array of objects keyed by column name; an absent metric is stored as NULL.
-- synced_at is the time of this statement, which runs after the user lock, not the start of
-- the transaction, which may have waited for another sync.
INSERT INTO mentorix.client_health_daily_metrics (
  client_user_id, metric_date, steps, active_energy_kcal, resting_heart_rate, avg_heart_rate,
  sleep_minutes, body_weight_kg, source, synced_at
)
SELECT sqlc.arg(client_user_id)::uuid, d.metric_date, d.steps, d.active_energy_kcal,
       d.resting_heart_rate, d.avg_heart_rate, d.sleep_minutes, d.body_weight_kg,
       sqlc.arg(source)::text, statement_timestamp()
FROM jsonb_populate_recordset(NULL::mentorix.client_health_daily_metrics, sqlc.arg(days)::jsonb) AS d
ON CONFLICT (client_user_id, metric_date) DO UPDATE
SET steps = EXCLUDED.steps,
    active_energy_kcal = EXCLUDED.active_energy_kcal,
    resting_heart_rate = EXCLUDED.resting_heart_rate,
    avg_heart_rate = EXCLUDED.avg_heart_rate,
    sleep_minutes = EXCLUDED.sleep_minutes,
    body_weight_kg = EXCLUDED.body_weight_kg,
    source = EXCLUDED.source,
    synced_at = EXCLUDED.synced_at;

-- name: DeleteClientHealthDays :exec
DELETE FROM mentorix.client_health_daily_metrics
WHERE client_user_id = $1 AND metric_date = ANY (sqlc.arg(dates)::date[]);

-- name: DeleteAllClientHealthDays :exec
DELETE FROM mentorix.client_health_daily_metrics
WHERE client_user_id = $1;

-- name: MoveClientHealthDays :exec
-- Telegram link merge: the app's days go to the surviving account, and a day it already has
-- stays as it is. The source rows go with their user.
INSERT INTO mentorix.client_health_daily_metrics (
  client_user_id, metric_date, steps, active_energy_kcal, resting_heart_rate, avg_heart_rate,
  sleep_minutes, body_weight_kg, source, synced_at
)
SELECT sqlc.arg('to_user_id')::uuid, f.metric_date, f.steps, f.active_energy_kcal,
       f.resting_heart_rate, f.avg_heart_rate, f.sleep_minutes, f.body_weight_kg, f.source, f.synced_at
FROM mentorix.client_health_daily_metrics f
WHERE f.client_user_id = sqlc.arg('from_user_id')::uuid
ON CONFLICT (client_user_id, metric_date) DO NOTHING;

-- name: ListTrainerClientHealthDays :many
-- One statement reads the link, the consent and the days, so switching sharing off cannot
-- fall between a check and a read. No row means no link. The consent is part of the join to
-- the days: without it the one row of the link comes back with every day column NULL.
SELECT (tc.status = 'active' AND tc.shares_health)::boolean AS shared,
       d.metric_date, d.steps, d.active_energy_kcal, d.resting_heart_rate, d.avg_heart_rate,
       d.sleep_minutes, d.body_weight_kg, d.source, d.synced_at
FROM mentorix.trainers t
INNER JOIN mentorix.trainer_clients tc ON tc.trainer_id = t.id
LEFT JOIN mentorix.client_health_daily_metrics d
  ON d.client_user_id = tc.client_user_id
  AND tc.status = 'active' AND tc.shares_health
  AND d.metric_date BETWEEN sqlc.arg(from_date)::date AND sqlc.arg(to_date)::date
WHERE t.user_id = sqlc.arg(trainer_user_id)
  AND tc.client_user_id = sqlc.arg(client_user_id)
ORDER BY d.metric_date ASC;
