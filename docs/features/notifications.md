# Notifications

**Status:** implemented (three Telegram events, client settings API)  
**Code:** `internal/notification/` (outbox, worker, settings API), `internal/telegramnotify/` (message texts and the Bot API call), `db/migrations/000040_notification_outbox.up.sql`

## Purpose

A client hears in Telegram when a trainer assigns a program, updates it, or replies to a workout result. Each event is written to the `notification_outbox` table in the same transaction as the change that caused it. A worker in the API process sends the rows. A client can switch each category off with the settings API.

## Events

| Event type | Written by | Category switch | Dedupe key |
| --- | --- | --- | --- |
| `program_assigned` | `program.Store.SetClientProgramAssignment`, inside the assignment transaction | `program_updates` | `program_assigned:<completion_cycle_id>` |
| `program_synced` | `program.Store.SyncProgramAssignments`, one transaction per assignment, only when the update applied | `program_updates` | `program_synced:<assignment_id>:<version_id>` |
| `trainer_reply` | `workoutcomment.Store.CreateComment`, in the transaction that saves the reply | `trainer_replies` | `trainer_reply:<comment_id>` |

- A request that fails before its commit writes no row, so nothing is sent for a change that did not happen.
- The dedupe key is unique in the table. A second write of the same key does nothing while its row exists.
- No row is written when a program is removed (`program_id: null`), when an invite is accepted, or when a sync skips an assignment.
- The text is not stored. It is built when the row is sent, from current data.
- The leaderboard settings (`leaderboard_*`) are stored and returned. No event uses them yet.

## Worker

One worker runs in each API process (`cmd/api`), started with the server. Each pass:

1. Writes the marks that failed earlier (see [Delivery guarantees](#delivery-guarantees)).
2. Expires and prunes rows (see [Retention](#retention)). This runs on every pass, with or without a bot token.
3. Stops here when there is no sender (no `BOT_TOKEN`) or when Telegram has asked the sender to wait.
4. Claims the oldest due row and handles it. After a claim, the next pass runs at once; otherwise the worker waits 2 seconds.

### Claim and send

The claim is one short transaction. It locks the oldest due `pending` row with `FOR UPDATE SKIP LOCKED`, adds one attempt, and moves `next_attempt_at` one minute ahead. That minute is the lease. The transaction commits before Telegram is called, so no database connection is held during a send. Each step has its own limit: claim 1 second, all lookups of a row together 2 seconds, send 8 seconds, mark 2 seconds. One delivery takes at most 13 seconds.

Before sending, the worker checks, in order:

1. The category switch. No settings row means every category is on. Off gives `skipped`, reason `category off`.
2. The client's Telegram sign-in. None gives `skipped`, reason `no telegram identity`. A sign-in value that is not a chat id gives `failed`.
3. The event still holds for this recipient:
   - `program_assigned`: the assignment still belongs to the client with the same completion cycle, otherwise `skipped`, `assignment changed`.
   - `program_synced`: the assignment still belongs to the client and still points at the row's version, otherwise `skipped`, `assignment changed`. A later sync has its own row, so an older one is skipped.
   - `trainer_reply`: the comment still exists and belongs to the client, otherwise `skipped`, `comment deleted`.

The message is then rendered and sent.

### Outcomes

| Result | Row ends as | What happens next |
| --- | --- | --- |
| Telegram accepts the message | `sent`, channel `telegram`, `sent_at` set | nothing |
| Telegram answers 400 or 403 (chat gone, bot blocked) | `failed`, reason `telegram 400` or `telegram 403` | nothing, no retry |
| Telegram answers 429 | stays `pending` | retried at `retry_after` (1 second if missing); the whole sender waits that long, in this process only |
| Other Telegram error, timeout, network error | stays `pending` | retried with backoff |
| Database error while checking the row | stays `pending` | retried with backoff, no attempt limit |
| Row cannot be decoded or rendered, unknown event type, or a panic | stays `pending` | retried with backoff; `failed` on the fifth attempt |

Backoff starts at 30 seconds, doubles with each attempt, and stops at 1 hour. Failures are logged with the notification id, user id, event type, attempt count and reason code. The log never holds message text.

### Writing outcomes

Every outcome write matches the row's recipient and the attempt number of the claim, and only applies while the row is `pending`. A row that was claimed again, or whose recipient changed in an account merge, matches nothing. The worker then logs `no longer held` and leaves the row as it is.

### Restart and shutdown

- **Restart.** `pending` rows stay in the table and the next pass takes them. A row leased to a process that died is claimed again when its minute ends.
- **Shutdown** (SIGTERM). Claims stop as soon as shutdown starts. The HTTP server gets 10 seconds. Then the worker gets 15 seconds to finish: a delivery in flight normally completes and is marked, and marks that failed earlier are tried once more. If the 15 seconds run out, the send is cancelled. The cancelled attempt counts as a network error and is retried after the 30-second backoff. The worker has 3 more seconds to write the outcome. The worst case is about 28 seconds after SIGTERM, inside Render's 30-second grace period.

## Delivery guarantees

A restart or a failed send does not lose a message, but a message can arrive twice.

- The row exists before the response to the request that caused it, because both are written in one transaction.
- A send error leaves the row `pending` unless Telegram refused the message for good. The other ways a row ends without being sent are listed under Outcomes and the next section.
- When Telegram accepts a message but the mark fails, the process keeps the message in memory and retries the mark on later passes and once more when the worker stops. It does not send the message again. Entries are dropped after 7 days.
- A duplicate is still possible when Telegram accepted a message and the worker did not record it:
  - the process dies (crash, kill, deploy) before the mark is written; a restarted worker sends it again after the lease;
  - the send ends with an error that does not prove refusal: a timeout, a network error, a 5xx answer, or a cancellation at shutdown. The row is retried after backoff;
  - the holder stalls for longer than the one-minute lease and another instance claims the row.
- Two instances at once (during a deploy) do not take the same row, because of `SKIP LOCKED` and the lease.

## When a row is skipped instead of sent

A `skipped` row is final.

- The category was off when the row came due. Settings are read at send time: switching a category off skips its pending rows when they come due, and switching it on again does not send rows already skipped.
- The client has no Telegram sign-in (for example, a client who signed in only with Google or Apple and has not linked Telegram).
- The event no longer holds for the recipient (see the checks above).
- The row expired (see Retention).

## Retention

- `program_assigned` and `program_synced` rows expire 48 hours after `created_at`; `trainer_reply` rows after 7 days. An expired `pending` row becomes `skipped`, reason `expired`. Expiry is checked when a row is due, so a row waiting for a retry expires at its next due time, at most 1 hour late (backoff is capped at 1 hour).
- Finished rows (`sent`, `skipped`, `failed`) are deleted 30 days after `created_at`. The worker does this itself, at most once an hour. The janitor does not touch the table.

## Payload

The payload holds ids only:

- `program_assigned`: `trainer_id`, `assignment_id`, `program_version_id`, `completion_cycle_id`;
- `program_synced`: `trainer_id`, `assignment_id`, `program_version_id`;
- `trainer_reply`: `trainer_id`, `comment_id`, `completion_id`.

The payload and `last_error` never hold text, names, results, comments, tokens or chat ids. The chat id is the client's Telegram sign-in, read from `auth_identities` at send time.

## Settings

`GET /client/notification-settings` and `PUT /client/notification-settings` serve any signed-in user, with no role needed. The five booleans are `trainer_replies`, `program_updates`, `leaderboard_new`, `leaderboard_overtaken` and `leaderboard_reactions`. The contract is in [api/openapi.yaml](../../api/openapi.yaml).

- Without a settings row, every category is on, and `GET` answers with all five `true`.
- `PUT` replaces all five values. A missing, `null` or non-boolean value gives `400`. The answer is the stored object. Repeating the same body changes nothing.
- `PUT` for an account that no longer exists gives `404 user_not_found`.
- The settings row goes with the account ([account-deletion.md](account-deletion.md)).
- On a Telegram link merge ([auth.md](auth.md)), the settings chosen in the app replace those of the Telegram account, and the app account's pending rows move to the surviving account.

## Without a bot token

Without `BOT_TOKEN` the worker starts and sends nothing. Events are still written, and rows expire on their normal schedule as `skipped`, reason `expired`. The API logs one info line at boot to say so. If a token is set later, rows that have not expired yet are sent.

## Warning: restored stage copies

A copy of the stage database can hold `pending` rows and settings of real users. If the API starts on such a copy with the real `BOT_TOKEN`, the worker sends those messages to real people at once, because their rows are already due. Start a restored copy without `BOT_TOKEN`. The Bot API address is fixed in `internal/telegram`, so no setting points a copy at a fake server.

## Code

| File | Role |
| --- | --- |
| `internal/notification/events.go` | writes the rows, called from the stores in the same transaction |
| `internal/notification/worker.go` | loop, claim, lease, outcome writes, shutdown |
| `internal/notification/deliver.go` | checks, text lookup, mapping of Telegram errors to outcomes |
| `internal/notification/settings.go`, `handlers.go` | settings service and routes |
| `internal/telegramnotify/` | message texts and the Bot API call |
| `db/queries/notification.sql` | queries behind the worker and settings |

## See also

- [telegram-bot.md](telegram-bot.md): the bot and the list of events
- [programs.md](programs.md): what a client gets when a sync skips it
- [workout-comments.md](workout-comments.md): where trainer replies come from
- [account-deletion.md](account-deletion.md): what happens to rows when an account goes
- [garbage-cleanup.md](garbage-cleanup.md): other automatic deletes
