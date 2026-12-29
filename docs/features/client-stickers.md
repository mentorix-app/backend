# Client day stickers

**Status:** implemented  
**Code:** `internal/clientsticker/` (`handlers.go`, `service.go`, `store.go`, `model.go`), `db/queries/client_sticker.sql`, migration `000038_client_day_stickers`  
**Contract:** `api/openapi.yaml`, tag `client`, operations `clientListStickers`, `clientPutSticker`, `clientDeleteSticker`

## Purpose

A sticker is a short note that a signed-in user pins to one calendar day, for example a planned run or a sleep reminder. It is the user's own note. Nobody else reads it: not a trainer, not an admin, not the Telegram bot.

## Who and what

- Any signed-in user may use the routes, whatever roles the account has. No trainer link is needed. Every query filters by the user id from the token.
- One sticker per user per calendar date. A write to a date that already has one replaces it.
- A sticker has an `icon`, a `color` and a `text`. Icon and color come from fixed sets. The sets are defined in `internal/clientsticker/model.go` and in the OpenAPI schemas.
- Stickers do not affect anything else. Workout completions, analytics, the Telegram bot and the trainer views ignore them.

## Validation

Icon and color are checked in Go against the fixed sets, not by a database CHECK. A new icon or color then needs a code change only, not a migration. The table checks the text length, so any other writer keeps the same bound.

Text:

- It is trimmed of surrounding whitespace first, then checked.
- It holds 1 to 200 characters. The count is in Unicode code points, so an emoji counts as one.
- Control characters are refused, except the line break, carriage return and tab. The NUL byte is among them; Postgres refuses it anyway.
- Unicode format characters (category Cf) are refused, such as the right-to-left override, which can reorder the text on screen. The zero-width space, non-joiner and joiner stay allowed, because scripts and emoji sequences need them.
- It must show at least one visible character. Text made only of invisible characters is refused.

Dates:

- A date is accepted only as a real calendar date written exactly as `YYYY-MM-DD`. `2026-1-5` and `2026-02-30` are refused.
- A write has no lower bound, so a past day can get a sticker. The upper bound is the server's UTC date plus 367 days: the product limit is 366 days ahead, and the extra day covers a user east of UTC whose local date is already a day ahead of the server's.
- The list needs both `from` and `to`. Both days are included, `from` may not be after `to`, and the range may hold at most 93 days.

## Writes

A write creates the sticker of a day or replaces the one that is there, so repeating the same call leaves the same sticker. `created_at` keeps the time of the first write. `modified_at` is set on every write. The answer is the sticker as stored, with status `200` for a create and for a replace alike.

## Delete

The delete removes the sticker of a day. A day with no sticker also answers `204`, so repeating the call is safe. Only a malformed date is refused.

## Errors

The error body is the usual `code` and `message` pair.

| Answer | When |
| ------ | ---- |
| `400 bad_request` | A malformed date, a write date too far ahead, invalid JSON, an unknown icon or color, empty, too long or control-character text, a missing or malformed `from` or `to`, `from` after `to`, a list range over 93 days |
| `401` | No token or a bad one. Checked before the body is read. |
| `404 user_not_found` | A write with a valid token of an account that no longer exists. The list and the delete answer as for an account with no stickers. |
| `413 payload_too_large` | A write body over 16000 bytes. Checked after the token. |

## Telegram link merge

When a Telegram links to an account that already exists, the empty app account is deleted (see [auth.md](auth.md)). Its stickers move to the Telegram account in the same transaction. When both accounts have a sticker for the same date, the one with the later `modified_at` stays whole. On equal times the Telegram account's sticker stays. A refused link moves nothing.

## Account deletion

The table has a foreign key to `users` with `ON DELETE CASCADE`. Deleting the account removes its stickers together with the user row; the deletion has no step of its own for them. See [account-deletion.md](account-deletion.md). Rolling back migration 38 drops the table, and with it every sticker.

## Table

`mentorix.client_day_stickers`: `user_id` (foreign key to `users`, cascade), `sticker_date` (date), `icon`, `color`, `text`, `created_at`, `modified_at`. The primary key is `(user_id, sticker_date)`.

## Not covered

Edit history, sharing with a trainer, reminders or push messages, and more than one sticker per day.

## See also

- [account-deletion.md](account-deletion.md)
