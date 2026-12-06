# Workout completions

**Status:** implemented (bot, database, app)  
**Code:** `internal/workoutcompletion/`, `internal/telegrambot/workout.go`, `internal/trainerclient/client_app.go`

## Purpose

Clients mark workout days in Telegram or in the app (result as text goes to the log). History is not deleted during sync, clearing, or reassignment. Checkmarks are tracked by `(completion_cycle_id, day_key)` pair.

## Database

- `program_week_days.day_key` and `program_version_week_days.day_key` (copied on freeze)
- `program_assignments.completion_cycle_id` (new on assignment or `program_id` change; stays the same on sync; repeating the same `program_id` in `PUT` returns `already_assigned`)
- `client_workout_completions` is the log; `source` is `telegram` or `app`

Migrations: `000020_workout_completions`, `000033_workout_completion_source_app` (widens the source check), `000036_program_block_settings` (rewrites removed block types in `day_snapshot`).

## Snapshot

`day_snapshot` is the day as the client saw it: `blocks` in order, each with `block_type`, `instruction`, its exercises (`name`, `name_ru`, `sets`, `reps`, `instruction`), and `rounds`, `duration_sec`, `time_cap_sec`, `work_sec`, `rest_sec` when set (keys absent when null). A note in the day is a block with `block_type: note`, its text in `instruction` and `exercises: []`. Blocks the client cannot see are left out ([program-block-visibility.md](program-block-visibility.md)). Migration `000036` renamed the block type `ladder`, `death_by` and `complex` to `skill_work` in existing snapshots and changed nothing else.

## Telegram

On the day screen, «Тренировка выполнена» prompts for a result and offers «Отмена»; on submit, the result is inserted and shown as ✅.  
In day selection, completed days show «✅ День N»; a week with all workouts done shows «✅ Неделя N». Rest days (no exercise, see [programs.md](programs.md)) have no completion button, and a typed result for one is refused; they do not count in either mark.  
A pending state is stored in Redis at `mentorix:telegram:workout_pending:{telegram_user_id}` with a 30-minute TTL; any bot button press clears it.

## App

The app marks a day with `POST /client/trainers/{trainer_id}/completions` and reads the checkmarks as `completed_days`. The checks and answers are in [client-app.md](client-app.md); the row is the same, with `source = 'app'`. The app writes through `CompleteForAssignment`, one conditional insert that needs the assignment to still have the cycle the client saw; the bot keeps `Complete`.

## See also

- [telegram-bot.md](telegram-bot.md)
- [programs.md](programs.md)
- [trainer-clients.md](trainer-clients.md)
