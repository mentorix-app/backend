# Workout comments

**Status:** implemented  
**Code:** `internal/workoutcomment/`, read in `internal/analytics/`, notification row in `internal/notification/`, message text in `internal/telegramnotify/`

## Purpose

Trainers reply to a client's workout result (chat in web). Currently limited to **one reply per result**; attempting another returns `409`. Future expansion to mini-chat will remove the UNIQUE constraint and the service check; the API contract stays the same.

## Database

- `client_workout_completion_comments` stores trainer replies with `client_workout_completion_id` (FK CASCADE), `trainer_id`, and `comment_text` (UNIQUE per completion).

Migration: `000025_workout_completion_comments`.

## API

- `POST /trainer/clients/{client_user_id}/completions/{completion_id}/comments` (`createTrainerCompletionComment`) takes `{"text"}` (1–2000 characters) and returns `201` with `{id, text, created_at}`. Returns `404` if the completion doesn't belong to that trainer-client pair; `409` if a reply already exists.
- Replies appear in `items[].comments` of the `GET /trainer/clients/{client_user_id}/completions` log (oldest first, fetched with one request per page).

## Telegram

The reply and a `trainer_reply` notification row are saved in one transaction. The worker then sends the client a push with the trainer's name when the client has an active iPhone device. Otherwise it sends a Telegram message with the trainer's name, program name (`program_name_ru`), week and day number, a quote of `result_text` (up to 500 characters), and the reply text. Nothing is sent when the client has neither an active device nor a Telegram sign-in, has switched off `trainer_replies`, or the reply no longer exists. Delivery and retention are in [notifications.md](notifications.md).

## See also

- [workout-completions.md](workout-completions.md)
- [notifications.md](notifications.md)
- [trainer-analytics.md](trainer-analytics.md)
