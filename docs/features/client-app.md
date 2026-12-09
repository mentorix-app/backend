# Client app: program, workout marks, stats

**Status:** implemented  
**Code:** `internal/trainerclient/` (`client_app.go`, `handlers_client_program.go`), `internal/analytics/handlers.go` (`GetClientTrainerAnalytics`), `internal/workoutcompletion/`

## Purpose

The mobile app does what the Telegram bot does for a client: read the program, mark a workout day done with a text result, read the stats with the trainer's replies. The result stays a text. Every answer is a JSON object, so structured results (sets, weight, repetitions) and per-day fields can be added later as new fields.

## Access

- Bearer token. The client is the token's user; no role is required. The trainer is named in the path, `/client/trainers/{trainer_id}/...`, with the ids from `GET /client/trainers`. Nothing is read from the query or the body to pick the trainer, and there is no active-trainer state in Redis for the app.
- The caller needs an active link with that trainer (`trainer_clients`), checked on every call as the bot does. The routes answer differently:

| Route | Not linked (also a deleted user's token) | Blocked by the trainer |
| ----- | ----- | ----- |
| program, completions | `403 client_not_linked` | `422 client_blocked` |
| analytics | `404 client_not_found` | `404 client_not_found` |

The analytics answer is the signed-link page's, kept the same on purpose.

## Program

`GET /client/trainers/{trainer_id}/program` returns `trainer_id`, `trainer_display_name`, `assignment`, `program` and `completed_days`.

- `assignment` has `assignment_id`, `program_id`, `program_version_id`, `completion_cycle_id` and `assigned_at`. `assignment` and `program` are `null` while the trainer has not assigned a program, and `completed_days` is then `[]`.
- `program` is built for the app, not the trainer's editor view: `program_id`, `name`, `name_ru`, `description`, `description_ru`, `category`, `difficulty`, `preview_image_url` and `weeks`. It has no owner ids, counters or draft state. Weeks, days and blocks are the trainer-side shapes, cut to the blocks this client may see ([program-block-visibility.md](program-block-visibility.md)). In a block, `client_user_ids` is `[]` for a shared block and holds only the caller for a restricted one, so other clients are never named. A note comes as a block with `block_type: note`, its text in `instruction` and `exercises: []`.
- Each exercise also carries `video_url`, `preview_image_url`, `description` and `description_ru`, read live from the exercise catalog with its names. Each is `""` when the catalog has none; a soft-deleted catalog exercise keeps its values. The two URLs reach the client only as `https` links with a host, no user info and at most 2048 characters; any other stored value is sent as `""`. The trainer API, the bot and the completion snapshot do not carry them.
- Every day carries `day_key`, the stable id of the day. `completed_days` is a list of `{day_key}` for the days marked done in the current completion cycle, ordered by key; it can name days a newer version no longer has.

## Trainers

`GET /client/trainers` lists the caller's trainers with an active link; the list rules are in [trainer-invites.md](trainer-invites.md). Each item also carries:

- `avatar_url`: the trainer's photo as a signed relative URL, valid 24 hours and served without a token. It is `""` when the trainer has no photo.
- `program_summary`: where the caller stands in the program this trainer assigned, or `null` while there is no active assignment. It is read from the same view of the program as `GET .../program`, so blocks limited to other clients are left out, and a day with no exercise the caller sees is a rest day. Only the current completion cycle counts.
  - `program_id`, `name` and `name_ru` name the version the caller is on.
  - `total_training_days` counts the training days the caller sees; `completed_days` counts those marked in the cycle. Rest days are neither counted nor offered as the next day.
  - `next_day` is `{week_number, day_number, day_key}` of the first training day not marked yet, in display order. It is `null` when every training day is done or the program has none.
  - `last_completed_at` is the latest mark of the cycle, or `null` when nothing is marked.
  - `has_leaderboard_next` is always `false` until the leaderboard exists.

## Marking a day

`POST /client/trainers/{trainer_id}/completions` with `program_assignment_id`, `program_version_id`, `completion_cycle_id`, `day_key` and `result_text` answers `201` with `id`, `day_key`, `week_number`, `day_number`, `completed_at` and `result_text`.

- The three ids are the ones of the program answer the app was showing. If any of them is no longer current, or the client has no assignment, the answer is `409 program_changed` and nothing is written; the app reloads the program. The cycle is needed because a reassignment keeps the assignment row and a return to an earlier program brings the same version back: only the cycle tells the first stay from the third.
- The write is conditional on those ids too. One statement inserts the row only while the assignment still has the cycle, version, client and trainer and the link is active; it takes no lock on the assignment row, because the trainer's reassignment and account deletion lock the trainer or user first and a lock here made them deadlock. A mark that runs at the same moment as a reassignment may land in the old cycle, as in the bot; a stale request after the reassignment committed is always refused (`409 program_changed`). The checks before the write exist for the clear answers: not linked, blocked, day not found.
- The day is looked up by `day_key` in the visible version. It must hold at least one exercise the caller may see, as in the bot; otherwise `404 day_not_found`. That covers a rest day (no exercise, only notes), a key of another program, and a day whose exercises are all hidden from this client. The stored snapshot holds only the blocks the client sees.
- A day marked once in a cycle cannot be marked again: `409 workout_already_completed`.
- `result_text` is required, trimmed and at most 1000 characters (counted as characters, not bytes). It may not contain a NUL byte or another C0 control character other than a line break, carriage return or tab: `400` with `result_text contains control characters`. Bad JSON and a missing or zero id are `400` too.
- The body is limited to 16000 bytes (`413 payload_too_large`), checked after the token.
- The row has `source = 'app'`; the bot writes `telegram`. The text rules and the snapshot are those of `workoutcompletion.Service` ([workout-completions.md](workout-completions.md)), which the bot uses; the control-character check is the app's alone.

## Stats

`GET /client/trainers/{trainer_id}/analytics` returns the body of the signed-link page ([client-analytics.md](client-analytics.md)) for the token's user and that trainer. `expires_at` belongs to the signed link: it is `null` here and the link's expiry on the page. An unexpected error keeps its cause for the request log and never puts it in the body.

## Not covered

Structured results, idempotency keys for offline sync, editing or deleting a mark, client comments, trainer notifications for app marks, rate limits.

## See also

- [trainer-invites.md](trainer-invites.md) for `GET /client/trainers`
- [telegram-bot.md](telegram-bot.md)
