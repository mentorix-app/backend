# Notifications

**Status:** implemented (seven events, iOS push with Telegram fallback, client settings API)  
**Code:** `internal/notification/` (outbox, worker, push, settings API, Arena events in `leaderboard.go`), `internal/apns/` (APNs client), `internal/telegramnotify/` (message texts, the Bot API call, app link buttons), `db/migrations/000040_notification_outbox.up.sql`, `db/migrations/000041_push_devices.up.sql`, `db/migrations/000043_leaderboard_reactions.up.sql`, `db/migrations/000044_leaderboard_moderation.up.sql`

## Purpose

A client hears when a trainer assigns a program, updates it, or replies to a workout result, and about the Arena: a new leaderboard, being overtaken, and fires on a result. A trainer hears in Telegram when an athlete reports a result. Each event is written to the `notification_outbox` table in the same transaction as the change that caused it. A worker in the API process sends the rows to the client's iPhone by push when the client has an active device, otherwise to Telegram. A client can switch each category off with the settings API. Devices are described in [push-devices.md](push-devices.md).

## Events

| Event type | Written by | Category switch | Dedupe key |
| --- | --- | --- | --- |
| `program_assigned` | `program.Store.SetClientProgramAssignment`, inside the assignment transaction | `program_updates` | `program_assigned:<completion_cycle_id>` |
| `program_synced` | `program.Store.SyncProgramAssignments`, one transaction per assignment, only when the update applied | `program_updates` | `program_synced:<assignment_id>:<version_id>` |
| `trainer_reply` | `workoutcomment.Store.CreateComment`, in the transaction that saves the reply | `trainer_replies` | `trainer_reply:<comment_id>` |
| `leaderboard_new` | `program.Store.SetBlockLeaderboard`, when a leaderboard is created; one row per participant | `leaderboard_new` | `leaderboard_new:<leaderboard_id>:<user_id>` |
| `leaderboard_overtaken` | `leaderboard.Service.PutResult`, in the transaction of the result write | `leaderboard_overtaken` | none; at most one per 24 hours |
| `leaderboard_reactions` | `leaderboard.Service.PutReaction`, when a fire is put on a result | `leaderboard_reactions` | `leaderboard_reactions:<result_id>:<due time in microseconds>` |
| `leaderboard_reported` | `leaderboard.Service.ReportResult`, in the transaction of the report, only when no other report on the result is open | none; Telegram only, to the program's trainer | none; at most one per leaderboard and reported athlete in 24 hours |

- A request that fails before its commit writes no row, so nothing is sent for a change that did not happen.
- The dedupe key is unique in the table. A second write of the same key does nothing while its row exists.
- No row is written when a program is removed (`program_id: null`), when an invite is accepted, or when a sync skips an assignment.
- The text is built when the row is sent, from current data. The Arena events, their timing, skip reasons and texts are in [leaderboard-notifications.md](leaderboard-notifications.md).

## Worker

One worker runs in each API process (`cmd/api`), started with the server. Each pass:

1. Writes the marks that failed earlier (see [Delivery guarantees](#delivery-guarantees)).
2. Expires and prunes rows (see [Retention](#retention)), with or without a sender.
3. Stops here when neither channel is ready: each is absent (no `BOT_TOKEN` for Telegram, no APNs key for push) or paused.
4. Claims the oldest due row and handles it. After a claim, the next pass runs at once; otherwise the worker waits 2 seconds. A row whose channel is paused, or whose fire message is not due yet, goes back without using an attempt.

### Claim and send

The claim is one short transaction. It locks the oldest due `pending` row with `FOR UPDATE SKIP LOCKED`, adds one attempt, and moves `next_attempt_at` one minute ahead. That minute is the lease. The transaction commits before any channel is called, so no database connection is held during a send. Limits per step: claim 1 second, all lookups of a row 2 seconds, the send 8 seconds for all devices or for the Telegram call together, mark 2 seconds.

Before sending, the worker checks, in order:

1. The category switch. No settings row means every category is on. Off gives `skipped`, reason `category off`.
2. The client's active devices and Telegram sign-in. With neither, the row is `skipped`, reason `no telegram identity`. A Telegram sign-in that is not a chat id gives `failed` when there is no device; with a device, push is used.
3. The event still holds for this recipient, otherwise `skipped`:
   - `program_assigned`: the assignment still belongs to the client with the same completion cycle (`assignment changed`).
   - `program_synced`: the assignment still belongs to the client and points at the row's version (`assignment changed`). A later sync has its own row, so an older one is skipped.
   - `trainer_reply`: the comment still exists and belongs to the client (`comment deleted`).
   - `leaderboard_reported`: the athlete's result on the leaderboard has an open report (`no open report`).
   - The Arena events: see [leaderboard-notifications.md](leaderboard-notifications.md).

### Channel choice

The channel is chosen per attempt, from the devices and the Telegram sign-in read before the send.

- **Push** when APNs is configured and the client has at least one device seen in the last 30 days. The message goes to up to five of them, the most recently seen first, all at once.
- **Telegram** when push is not used and the client has a Telegram sign-in. Telegram also takes the message when Apple refuses it for our own settings and no device may have received it (see [APNs answers](#apns-answers)). Telegram messages are sent with link previews off.

Without `BOT_TOKEN`, only push is sent. A row for a client with a Telegram sign-in and no active device waits and expires as `skipped`, reason `expired`.

### Telegram outcomes

| Result | Row ends as | What happens next |
| --- | --- | --- |
| Telegram accepts the message | `sent`, channel `telegram`, `sent_at` set | nothing |
| Telegram answers 400 to a message with a link button | the message is sent once more without the button; that send decides the row, as below | nothing else |
| Telegram answers 400 or 403 (chat gone, bot blocked) | `failed`, reason `telegram 400` or `telegram 403` | nothing, no retry; when the message went to Telegram because of an APNs refusal, the row is retried instead |
| Telegram answers 429 | stays `pending` | retried at `retry_after` (1 second if missing); Telegram is left alone until then, in this process |
| Other Telegram error, timeout, network error | stays `pending` | retried with backoff |
| Database error while checking the row | stays `pending` | retried with backoff, no attempt limit |
| Row cannot be decoded or rendered, unknown event type, or a panic | stays `pending` | retried with backoff; `failed` on the fifth attempt |

### APNs answers

Apple's answer is read per device, and the row's result comes from the answers of one attempt. Only an answer that says the token is dead deletes a device.

| Apple's answer | Device | Row |
| --- | --- | --- |
| 200 | kept | `sent`, channel `push` |
| 410 `Unregistered` or `ExpiredToken` with Apple's time | deleted when the last registration is not after that time, otherwise kept | retried with backoff |
| 400 `BadDeviceToken` | deleted | retried with backoff |
| 400 `IdleTimeout`, 429 `TooManyRequests` | kept | retried with backoff |
| 500 or higher | kept | retried after 15 minutes, Apple's advice |
| Other 4xx (for example `DeviceTokenNotForTopic`, `BadTopic`, `PayloadTooLarge`, `InvalidProviderToken`, or 403 `ExpiredProviderToken` on a token under 20 minutes old) | kept | logged as a setting problem; no device is deleted in that attempt. Retried with backoff when another device gave no answer, a 5xx or a panic; otherwise sent to Telegram when the client has a sign-in, or retried |
| No answer: timeout or network error | kept | retried with backoff; push is paused for 30 seconds |
| Panic in the send code | kept | retried; `failed` on the fifth attempt |
| Request not built or token not signed (our setup) | kept | same as other 4xx answers |
| Any other status | kept | retried with backoff |

- A device Apple refused as dead is deleted even when another device accepted the message. A delete does not run when the device registered again after the send read it.
- When every device was deleted in an attempt, the row is retried at once, and the next attempt goes to Telegram when the client has a sign-in. If a delete failed, the retry waits for backoff.

Backoff starts at 30 seconds, doubles with each attempt, and stops at 1 hour. Logs carry the notification id, user id, event type, attempt count and reason code; device deletes carry the user id, device id and environment. No log line holds message text, a token or a chat id.

### Restart and shutdown

- **Restart.** `pending` rows stay in the table and the next pass takes them. A row leased to a process that died is claimed again when its minute ends.
- **Writing outcomes.** Every outcome write matches the row's recipient and the claim's attempt number, and applies only while the row is `pending`. A row that was claimed again, or whose recipient changed in an account merge, matches nothing; the worker logs `no longer held` and leaves it.
- **Shutdown** (SIGTERM). Claims stop at once. The HTTP server gets 10 seconds. The worker then gets 15 seconds: a delivery in flight normally completes and is marked, and earlier failed marks are tried once more. If the 15 seconds run out, the send is cancelled, counts as a network error, and is retried after the 30-second backoff. The worker has 3 more seconds to write the outcome. The worst case is about 28 seconds after SIGTERM, inside Render's 30-second grace period.

## Delivery guarantees

A restart or a failed send does not lose a message, but a message can arrive twice.

- The row exists before the response to the request that caused it, because both are written in one transaction.
- A send error leaves the row `pending` unless Telegram refused the message for good, or an APNs answer above ends it.
- When a channel accepts a message but the mark fails, the process keeps the message in memory, retries the mark on later passes and once more at shutdown, and does not send the message again. Entries are dropped after 7 days.
- A duplicate is still possible when a channel accepted a message and the worker did not record it: the process dies before the mark (a restarted worker sends it again after the lease); the send ends with an error that does not prove refusal (timeout, network error, 5xx, cancellation at shutdown); or the holder stalls past the one-minute lease and another instance claims the row.
- A repeated push for the same row carries the same apns id, so the phone replaces the earlier notification. Two instances at once do not take the same row, because of `SKIP LOCKED` and the lease.
- Rarely, one event reaches a client by push and by Telegram. A device gives no answer, so the row is retried. Later Apple reports that device dead and no other device is active, so the next attempt sends to Telegram. The phone may already have shown the push.

## When a row is skipped instead of sent

A `skipped` row is final, except a `leaderboard_overtaken` or `leaderboard_reported` row that a later event queues again ([leaderboard-notifications.md](leaderboard-notifications.md)). A skip is written only while the payload is still the one the row was claimed with; otherwise the row is claimed again when its lease ends. The reasons are: the category was off when the row came due; the client has no active device and no Telegram sign-in; the event no longer holds for the recipient (see the checks above); or the row expired (see Retention). Settings are read at send time: switching a category off skips its pending rows when they come due, and switching it on again does not send rows already skipped.

## Retention

- `program_assigned`, `program_synced`, `leaderboard_overtaken` and `leaderboard_reported` rows expire 48 hours after `created_at`; `leaderboard_new` and `leaderboard_reactions` rows 49 hours after it, so a message due up to an hour later is not expired early; `trainer_reply` rows after 7 days. An expired `pending` row becomes `skipped`, reason `expired`. Expiry is checked when a row is due, so a row waiting for a retry expires at its next due time, at most 1 hour late.
- Finished rows (`sent`, `skipped`, `failed`) are deleted 30 days after `created_at`. The worker does this itself, at most once an hour. The janitor does not touch the table.

## What a push contains

- The alert text is in English when the device locale starts with `en`, and in Russian otherwise. A program event shows the program name, cut to 100 characters, after a short phrase that says whether the program is new or updated. A trainer reply shows the trainer's name, cut to 100 characters, and says that the trainer replied to a workout. A generic word stands in for a missing name. Arena alerts are in [leaderboard-notifications.md](leaderboard-notifications.md).
- The payload has the alert, the sound `default`, the event type, a route in the app (`/trainers/{trainer_id}` for program events, `/completions/{completion_id}` for replies, `/arena/{leaderboard_id}` for Arena events) and the ids the route needs.
- The push leaves out training results, scores and notes, week and day numbers, the reply and comment text, program content, the Telegram chat id and every token. The Telegram message keeps the full text.

## Payload

The outbox payload holds ids only, and for a fire message its time window. `last_error` holds a short reason code, never text, names, results, comments, tokens or chat ids. The chat id is the client's Telegram sign-in, read from `auth_identities` at send time.

## Settings

`GET /client/notification-settings` and `PUT /client/notification-settings` serve any signed-in user, with no role needed. The contract is in [api/openapi.yaml](../../api/openapi.yaml).

- Without a settings row, every category is on, and `GET` answers with all of them `true`.
- `PUT` replaces all the category values at once. A missing, `null` or non-boolean value gives `400`. Repeating the same body changes nothing. For an account that no longer exists, `PUT` gives `404 user_not_found`.
- The settings row goes with the account ([account-deletion.md](account-deletion.md)).
- On a Telegram link merge ([auth.md](auth.md)), the settings chosen in the app replace those of the Telegram account. The app account's pending rows and push devices move to the surviving account.

## Without a sender and restored copies

Without `BOT_TOKEN` and without the APNs key the worker starts and sends nothing. Events are still written, and rows expire on their normal schedule as `skipped`, reason `expired`. The API logs one info line at boot to say so. If a token or a key is set later, rows that have not expired yet are sent.

A copy of the stage database can hold `pending` rows, settings and device registrations of real users. If the API starts on such a copy with a real `BOT_TOKEN` or APNs key, the worker sends those messages at once, because their rows are already due. Start a restored copy without both. The Bot API address is fixed in `internal/telegram` and the APNs hosts in `internal/apns`, so no setting points a copy at a fake server.

## See also

- [push-devices.md](push-devices.md): registration, lifecycle, APNs configuration
- [telegram-bot.md](telegram-bot.md): the bot and the list of events
- [workout-comments.md](workout-comments.md): where trainer replies come from
- [account-deletion.md](account-deletion.md): what happens to rows when an account goes
