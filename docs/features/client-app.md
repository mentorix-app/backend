# Client app: program, workout marks, stats

**Status:** implemented  
**Code:** `internal/trainerclient/` (`client_app.go`, `handlers_client_program.go`), `internal/analytics/handlers.go` (`GetClientTrainerAnalytics`), `internal/workoutcompletion/`, `internal/clientcompletion/` (completion history)

## Purpose

The mobile app does what the Telegram bot does for a client: read the program, mark a workout day done with a text result, read the stats with the trainer's replies. The result stays a text. Every answer is a JSON object, so structured results (sets, weight, repetitions) and per-day fields can be added later as new fields.

## Access

- Bearer token. The client is the token's user; no role is required. The trainer is named in the path, `/client/trainers/{trainer_id}/...`, with the ids from `GET /client/trainers`. Nothing is read from the query or the body to pick the trainer, and there is no active-trainer state in Redis for the app.
- The caller needs an active link with that trainer (`trainer_clients`), checked on every call as the bot does. The routes answer differently:

| Route | Not linked (also a deleted user's token) | Blocked by the trainer |
| ----- | ----- | ----- |
| program, completions | `403 client_not_linked` | `422 client_blocked` |
| analytics | `404 client_not_found` | `404 client_not_found` |

The analytics answer is the signed-link page's, kept the same on purpose. The completion history routes name no trainer, so this table does not apply to them ([completion history](#completion-history)).

## Program

`GET /client/trainers/{trainer_id}/program` returns `trainer_id`, `trainer_display_name`, `assignment`, `program` and `completed_days`.

- `assignment` has `assignment_id`, `program_id`, `program_version_id`, `completion_cycle_id` and `assigned_at`. `assignment` and `program` are `null` while the trainer has not assigned a program, and `completed_days` is then `[]`.
- `program` is built for the app, not the trainer's editor view: `program_id`, `name`, `name_ru`, `description`, `description_ru`, `category`, `difficulty`, `preview_image_url` and `weeks`. It has no owner ids, counters or draft state. Weeks, days and blocks are the trainer-side shapes, cut to the blocks this client may see ([program-block-visibility.md](program-block-visibility.md)). In a block, `client_user_ids` is `[]` for a shared block and holds only the caller for a restricted one, so other clients are never named. A note comes as a block with `block_type: note`, its text in `instruction` and `exercises: []`.
- Each exercise also carries `video_url`, `preview_image_url`, `description` and `description_ru`, read live from the exercise catalog with its names. Each is `""` when the catalog has none; a soft-deleted catalog exercise keeps its values. The two URLs reach the client only as `https` links with a host, no user info and at most 2048 characters; any other stored value is sent as `""`. The trainer API, the bot and the completion snapshot do not carry them.
- A block the caller takes part in a leaderboard of carries `leaderboard: {leaderboard_id, title, score_type}`; otherwise `leaderboard` is `null` ([leaderboards.md](leaderboards.md)).
- Every day carries `day_key`, the stable id of the day. `completed_days` is a list of `{day_key, completed_at, completion_id}` for the days marked done in the current completion cycle, ordered by key; it can name days a newer version no longer has. `completed_at` is the UTC time of the mark, and `completion_id` opens that mark with `GET /client/completions/{completion_id}`.

## Trainers

`GET /client/trainers` lists the caller's trainers with an active link; the list rules are in [trainer-invites.md](trainer-invites.md). Each item also carries:

- `avatar_url`: the trainer's photo as a signed relative URL, valid 24 hours and served without a token. The trainer's uploaded photo comes first, then the Telegram photo. It is `""` when the trainer has neither ([user-avatar.md](user-avatar.md)).
- `shares_health`: whether the caller shares health data with this trainer. It starts `false`; see [Sharing health data](#sharing-health-data).
- `program_summary`: where the caller stands in the program this trainer assigned, or `null` while there is no active assignment. It is read from the same view of the program as `GET .../program`, so blocks limited to other clients are left out, and a day with no exercise the caller sees is a rest day. Only the current completion cycle counts.
  - `program_id`, `name` and `name_ru` name the version the caller is on.
  - `total_training_days` counts the training days the caller sees; `completed_days` counts those marked in the cycle. Rest days are neither counted nor offered as the next day.
  - `next_day` is `{week_number, day_number, day_key}` of the first training day not marked yet, in display order. It is `null` when every training day is done or the program has none.
  - `last_completed_at` is the latest mark of the cycle, or `null` when nothing is marked.
  - `has_leaderboard_next` is `true` when the next day has a block with a leaderboard the caller takes part in ([leaderboards.md](leaderboards.md)).

## Sharing health data

`PATCH /client/trainers/{trainer_id}/sharing` sets whether the caller shares health data with that trainer. The body is `{"shares_health": true}` or `false`; the field is required and must be a boolean. The answer is `200` with `trainer_id` and `shares_health`, the value now in force.

- Every link starts with `false`. Only an active link can change, and repeating the current value changes nothing.
- `sharing_modified_at` (in `trainer_clients`) moves only when the value changes. The API does not return it.
- Errors: `400 bad_request` for invalid JSON, a trainer id that is not a UUID, or a missing or non-boolean `shares_health`; `401` without a valid token; `403 client_not_linked` when the caller has no link with that trainer, an unknown trainer id included; `422 client_blocked` when the trainer blocked the caller; `413 payload_too_large` over 16 KB, checked after the token.
- `GET /client/trainers` lists the same value as `shares_health` on each item.
- While it is on, the trainer reads the client's stored health days, including those from before the switch was turned on. Turning it off closes that read at once. See [client-health.md](client-health.md).

## Marking a day

`POST /client/trainers/{trainer_id}/completions` with `program_assignment_id`, `program_version_id`, `completion_cycle_id`, `day_key` and `result_text` answers `201` with `id`, `day_key`, `week_number`, `day_number`, `completed_at` and `result_text`.

- The three ids are the ones of the program answer the app was showing. If any of them is no longer current, or the client has no assignment, the answer is `409 program_changed` and nothing is written; the app reloads the program. The cycle is needed because a reassignment keeps the assignment row and a return to an earlier program brings the same version back: only the cycle tells the first stay from the third.
- The write is conditional on those ids too. One statement inserts the row only while the assignment still has the cycle, version, client and trainer and the link is active; it takes no lock on the assignment row, because the trainer's reassignment and account deletion lock the trainer or user first and a lock here made them deadlock. A mark that runs at the same moment as a reassignment may land in the old cycle, as in the bot; a stale request after the reassignment committed is always refused (`409 program_changed`). The checks before the write exist for the clear answers: not linked, blocked, day not found.
- The day is looked up by `day_key` in the visible version. It must hold at least one exercise the caller may see, as in the bot; otherwise `404 day_not_found`. That covers a rest day (no exercise, only notes), a key of another program, and a day whose exercises are all hidden from this client. The stored snapshot holds only the blocks the client sees.
- A day marked once in a cycle cannot be marked again: `409 workout_already_completed`.
- `result_text` is required, trimmed and at most 1000 characters (counted as characters, not bytes). It may not contain a NUL byte or another C0 control character other than a line break, carriage return or tab: `400` with `result_text contains control characters`. Bad JSON and a missing or zero id are `400` too.
- The body is limited to 16000 bytes (`413 payload_too_large`), checked after the token.
- The row has `source = 'app'`; the bot writes `telegram`. The text rules and the snapshot are those of `workoutcompletion.Service` ([workout-completions.md](workout-completions.md)), which the bot uses; the control-character check is the app's alone.

## Completion history

`GET /client/completions?from=&to=` lists the caller's marks from every trainer whose link is active, from both sources: the app and the Telegram bot. Both bounds are required and in RFC 3339 with a zone. `from` is included and `to` is excluded. `from` must be before `to`, and the window may be at most 93 days; otherwise the answer is `400 bad_request`. The list is not paged, and `items` is `[]` when the window holds no mark. Items are newest first by `completed_at`. Times are UTC; grouping by day is left to the client.

Each item has:

- `completion_id`, `completed_at`, `result_text` and the mark's `day_key`.
- `trainer_id` and `trainer_display_name`.
- `program_id`, `program_name`, `program_name_ru`, `week_number` and `day_number`. These come from the snapshot saved with the mark, not from the current program. `program_id` is `null` once the program is deleted; the names stay.
- `trainer_comment`: `{text, created_at}`, or `null` while the trainer has not replied.
- `is_current_cycle`: `true` when the mark belongs to the completion cycle of the trainer's current assignment and its day is still in the assigned version. A mark from an earlier assignment, or of a day the current version no longer has, is `false`, and so is any mark when the trainer has no active assignment for the caller.
- `leaderboard_results`: the caller's results in the leaderboards of that day, from the current assignment only. A mark from an earlier program has `[]` ([leaderboards.md](leaderboards.md)).

`GET /client/completions/{completion_id}` returns one item in the same shape. A mark that is not the caller's, does not exist, or belongs to a trainer whose link is not active answers `404 not_found`. An id that is not a UUID answers `400 bad_request`. A missing or invalid token answers `401`.

Both routes need a bearer token and no role. Because they name no trainer, a caller without an active link gets an empty list, never `403` or `422`, and a blocked link hides that trainer's marks.

## Stats

`GET /client/trainers/{trainer_id}/analytics` returns the body of the signed-link page ([client-analytics.md](client-analytics.md)) for the token's user and that trainer. `expires_at` belongs to the signed link: it is `null` here and the link's expiry on the page. An unexpected error keeps its cause for the request log and never puts it in the body.

## Not covered

Structured results, idempotency keys for offline sync, editing or deleting a mark, client comments, trainer notifications for app marks, rate limits.

## See also

- [trainer-invites.md](trainer-invites.md) for `GET /client/trainers`
- [telegram-bot.md](telegram-bot.md)
