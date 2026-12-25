# Client health

**Status:** implemented  
**Code:** `internal/clienthealth/` (`handlers.go`, `service.go`, `store.go`, `model.go`), `db/queries/client_health.sql`, migration `000045_client_health_daily_metrics`  
**Contract:** `api/openapi.yaml`, operations `clientListHealthDays`, `clientSyncHealthDays`, `clientDeleteHealthDays` (tag `client`) and `trainerListClientHealthDays` (tag `trainer`)

## Purpose

The app reads daily totals from Apple Health or Health Connect on the phone and sends them here, one row of totals per calendar day. The owner reads and deletes their own rows. A trainer reads them only while the client shares health data with that trainer.

This feature is not the `/health` probe described in [health.md](health.md).

## Who may do what

- Any signed-in user may use the owner's three routes. No trainer link or role is needed. Every query filters by the user id from the token.
- A trainer reads one client's days with `GET /trainer/clients/{client_user_id}/health`. The caller needs the trainer role. An admin has no access and gets `403 forbidden`.
- No admin route reads or changes the rows.

## Sync

`PUT /client/health/daily` takes a `source` and 1 to 31 `items`, one item per day.

- `source` names the health system of the phone: `ios_healthkit` or `android_health_connect`. It is stored with the day.
- An item replaces its whole day. A metric that is absent or `null` means no data, so a metric the packet leaves out is cleared.
- An item with no metric at all removes the day. Empty days are not stored, so "no data" has one form.
- A repeated sync of the same day replaces the row. It does not add one.
- The last write wins for a day, whichever phone sent it.
- The same date twice in one packet is `400`.

## Validation

One bad value refuses the whole packet. Nothing is written. The answer is `400 bad_request`, and the message names the date and the field, for example `validation failed: 2026-12-20: steps is out of range`. The message never contains the value. A malformed date is named by its position in `items`, because the date itself is the bad value.

Metric ranges, both ends included:

| Metric | Range | Form |
| ------ | ----- | ---- |
| `steps` | 0 to 200000 | whole number |
| `active_energy_kcal` | 0 to 20000 | whole number |
| `resting_heart_rate`, `avg_heart_rate` | 20 to 250 | whole number |
| `sleep_minutes` | 0 to 1440 | whole number |
| `body_weight_kg` | 20 to 400 | rounded to two decimals first |

Dates:

- A date is a real calendar date written exactly as `YYYY-MM-DD`.
- A write accepts dates from 366 days before the server's UTC date to one day after it. The extra day covers a user east of UTC, who is already in tomorrow.
- A read needs `from` and `to`, both included. `from` may not be after `to`, and the range may hold at most 366 days.

## Reads

`GET /client/health/daily` and the trainer's read answer with `Cache-Control: private, no-store`, so no proxy and no dashboard server stores the values.

`GET /client/health/daily` returns the stored days from `from` to `to`, oldest first. Each item has the metrics, `source` and `synced_at`. A day without data has no item, so a missing date means no data. A read of an account that no longer exists answers `200` with no items.

## What the client app must do

- Stop syncing before it calls "delete my data". A sync that arrives after the delete writes the days again.
- Clamp or drop values outside the ranges above, and send whole numbers for the integer metrics. One bad value stops the whole packet, so the sync never passes until the value changes.
- Send at most 31 days in one packet. The body limit is 16000 bytes.
- When the user withdraws the phone's permission, the system answers with no data. The next sync sends those days without metrics, and the server clears them.

## Delete

`DELETE /client/health/daily` removes every day of the caller and answers `204`, also when there is nothing to remove. A valid token of an account that no longer exists answers `404 user_not_found` and removes nothing. After a Telegram link merge the days belong to the surviving account, so a device with the old token is not told they were deleted.

## Trainer access

`GET /trainer/clients/{client_user_id}/health` answers with the same items as the owner's read. It answers only when all of these hold:

- The caller has the trainer role.
- The link between the trainer and the client is active.
- The client shares health data with this trainer. The client turns this on with `PATCH /client/trainers/{trainer_id}/sharing`; see [client-app.md](client-app.md#sharing-health-data).

Within those rules:

- All stored days in the range are returned, also days from before the client turned sharing on. Turning sharing off closes access at once. The stored days stay, so turning it on again shows them.
- A blocked link answers `403 sharing_disabled`, even when the client has sharing on. A blocked client cannot change the switch (`422 client_blocked`).
- A client with no link to the trainer, and a client id that does not exist, both answer `404 client_not_found`. The trainer cannot tell them apart.
- The client id and the range are checked before the link is read. A bad range answers `400` without a lookup.
- The link, the consent and the days are read in one SQL statement, so turning sharing off cannot fall between a check and a read.

## Errors

The error body is the usual `code` and `message` pair.

| Answer | When |
| ------ | ---- |
| `400 bad_request` | Invalid JSON or a value of the wrong type, an unknown `source`, no items or more than 31, a malformed, repeated or out-of-window `date`, a metric out of range or not a whole number, a malformed `from` or `to`, `from` after `to`, a range over 366 days, a client id that is not a UUID |
| `401` | No token or a bad one. Checked before the body is read. |
| `403 forbidden` | Trainer route, and the caller is not a trainer. An admin included. |
| `403 sharing_disabled` | Trainer route, and the link is not active or the client does not share health data |
| `404 client_not_found` | Trainer route, and there is no link with that client |
| `404 user_not_found` | A sync or a delete with a valid token of an account that no longer exists |
| `413 payload_too_large` | A sync body over 16000 bytes. Checked after the token. |

## Telegram link merge

Linking a Telegram that already has an account deletes the empty app account (see [auth.md](auth.md)). Its days move to the Telegram account in the same transaction, before the delete, with `source` and `synced_at` unchanged. A day the Telegram account already has stays as it is. A refused link moves nothing. The merge locks both `users` rows, so a sync at the same moment waits for it.

## Account deletion

The table has a foreign key to `users` with `ON DELETE CASCADE`. Deleting the account removes its days. The deletion has no step of its own for them. See [account-deletion.md](account-deletion.md).

## Table

`mentorix.client_health_daily_metrics`: `client_user_id` (foreign key to `users`, cascade), `metric_date` (date), the nullable metrics `steps`, `active_energy_kcal`, `resting_heart_rate`, `avg_heart_rate`, `sleep_minutes` (integer) and `body_weight_kg` (numeric 5,2), `source` and `synced_at`. The primary key is `(client_user_id, metric_date)`. CHECK constraints hold the ranges, the source list, and at least one metric per row.

Rolling back migration 45 drops the table, and with it every stored day. The phones still hold the source data and can send it again.

## Locking

The sync and the delete first lock the caller's `users` row (`FOR NO KEY UPDATE`), so writes of one account run one after another. Account deletion locks the same row first, so the locks come in one order and cannot deadlock. A sync or a delete for a missing account answers `404 user_not_found`. Other users' requests do not wait.

## Privacy

- No metric value appears in a log line or an error message.
- Database backups keep deleted rows for as long as the backup is kept.

## Not covered

The app's screens, the dashboard tab, a steps ranking, a demo account, the privacy policy text, edits to a day's history, and more than one source for the same day.

## See also

- [client-app.md](client-app.md): the sharing switch
- [account-deletion.md](account-deletion.md)
