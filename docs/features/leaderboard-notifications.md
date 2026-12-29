# Arena notifications

**Status:** implemented (`leaderboard_new`, `leaderboard_overtaken`, `leaderboard_reactions`, `leaderboard_reported`)  
**Code:** `internal/notification/leaderboard.go` (send-time checks and texts), `internal/notification/events.go` (writers), `internal/leaderboard/service.go`, `reaction.go` and `report.go` (result writes, fires and reports), `internal/program/store_block_leaderboard.go` (new leaderboards), `db/queries/notification.sql`, `db/migrations/000043_leaderboard_reactions.up.sql`, `db/migrations/000044_leaderboard_moderation.up.sql`

## Purpose

Three events tell an athlete about the Arena. A fourth tells the program's trainer about a report on a result. They use the outbox, the worker, the channel choice and the category switches of [notifications.md](notifications.md). Payloads hold ids only. The text is built when the row is sent.

## Events

| Event | Written | Limit | Skipped when it is sent (reason) |
| --- | --- | --- | --- |
| `leaderboard_new` | when a trainer creates a leaderboard: one row per participant, due 5 minutes later | once per leaderboard and athlete (dedupe key `leaderboard_new:<leaderboard_id>:<user_id>`) | the leaderboard is off (`leaderboard off`), or the athlete no longer takes part (`not taking part`) |
| `leaderboard_overtaken` | in the transaction of a result write that moved athletes to a worse place; due at once | one message per athlete and leaderboard in 24 hours, see [Timing](#timing) | the leaderboard is off or the recipient no longer takes part (`leaderboard off`, `not taking part`); the recipient has no result (`no result`); the other athlete no longer takes part or has no result (`other athlete gone`); the recipient is no longer below the other athlete (`not overtaken`) |
| `leaderboard_reactions` | when a fire is put on a result, unless a pending message already covers it | one message per window, see [Timing](#timing) | the leaderboard is off or the owner no longer takes part (`leaderboard off`, `not taking part`); no fire is left in the window (`no reactions`) |
| `leaderboard_reported` | in the transaction of a report, when no other report on the result is open; due at once | one message per leaderboard and reported athlete in 24 hours, see [Reports](#reports) | no report on the result is open (`no open report`); the trainer has no Telegram sign-in (`no telegram identity`) |

## Timing

- New leaderboard: the 5 minutes come from the app clock. They let a trainer fix the title or undo a mistaken switch-on. Switching an existing leaderboard on again, renaming it and copying a block write no row. An athlete who gets the block later through a sync gets `program_synced` instead.
- Overtaken: places are read before and after the write, under the leaderboard lock. Every athlete whose place got worse, and who now ranks below the writer, gets a row, including those who shared the writer's place before. An identical resend changes no place and writes no row.
- Overtaken limit: one message per athlete and leaderboard in 24 hours. A `pending` row, however old, takes the new event and keeps its due time, attempts and expiry. A `sent` row blocks new events for 24 hours from `sent_at`, a `failed` one for 24 hours from `created_at`. A `skipped` row from the last 24 hours is queued again, due at once, with the new event. A skip does not end a row whose event was replaced after the claim; that row is claimed again when its lease ends.
- Fires: the first message is due 5 minutes after the first fire. Each message counts the fires from the end of the previous window up to its due time. The next message is due at least an hour after the previous due time. A fire put before the pending message is due is covered by it. Taking a fire back does not move the next message.
- Taking a fire back before its message is due deletes it, if that message covers it. A fire from an earlier window stays as removed (`removed_at`). Putting a removed fire again restores it with no new message. Putting a deleted fire again after its message is due starts a new message. The rules for athletes are in [leaderboards.md](leaderboards.md#fires).
- Lifetime: `leaderboard_overtaken` and `leaderboard_reported` rows expire 48 hours after `created_at`; `leaderboard_new` and `leaderboard_reactions` rows 49 hours after it ([notifications.md](notifications.md#retention)).
- Clock: the database clock dates each fire and alone decides whether a window has ended. The worker takes a share lock on the result before it counts, so a fire still being written is either counted or waits. Until its window has ended, a fire message waits without an attempt.
- Locked accounts: the writers take the athletes' user rows with `FOR KEY SHARE SKIP LOCKED`. An athlete whose user row is locked at that moment (account deletion, trainer activation, or the app account of a Telegram link merge) gets no `leaderboard_new` or `leaderboard_overtaken` row. The write does not wait for the lock. The Telegram account of a merge holds only `FOR NO KEY UPDATE`, which this lock does not conflict with, so it still gets its rows.

## Reports

- A report asks for a `leaderboard_reported` message to the program's trainer only when no other report on the result is open.
- The trainer gets at most one such message per leaderboard and reported athlete in 24 hours, also when the result is deleted and entered again. A `pending` row takes the new report and keeps its due time, attempts and expiry. A `sent` row blocks for 24 hours from `sent_at`, a `failed` one for 24 hours from `created_at`. A `skipped` row from the last 24 hours is queued again, due at once. A skip does not end a row that took a new report after the claim.
- The row is due at once. At send time the worker checks that the athlete's result on the leaderboard has an open report and skips the row when it does not, so a trainer who closes the reports, or a hide that closes them, leaves no message behind.
- The message goes to Telegram only, with no button. It has no settings switch, and a trainer with a registered iPhone still gets the Telegram message.
- The text names the leaderboard and the reported athlete. It never names the reporter or gives the reason.

## Texts

Telegram always gets the Russian text. A push gets English when the device locale starts with `en`, and Russian otherwise. A name is cut to 100 characters. A blank name is replaced by «Другой атлет» or «Another athlete» for an overtaken notice, and by «Атлет» or «An athlete» for fires.

| Event | Russian | English |
| --- | --- | --- |
| `leaderboard_new` | 🏆 Новый комплекс: `<title>` | 🏆 New workout: `<title>` |
| `leaderboard_overtaken` | `<name>` теперь выше тебя в `<title>`. Твоё место: `<place>` | `<name>` is now above you in `<title>`. Your place: `<place>` |
| `leaderboard_reactions` | 🔥 Твой результат в `<title>` оценили: `<name>` и ещё `<n>` | 🔥 Fire for your result in `<title>`: `<name>` and `<n>` more |
| `leaderboard_reported` | ⚑ Жалоба на результат в `<title>`: `<athlete>` | none, Telegram only |

- `<place>` is the place among the participants with a result. Equal results share a place.
- The name in a fire message is the earliest fire from an athlete who still takes part and has a name. Athletes who no longer take part are counted in `<n>`, and never named. If no such athlete is left, the fallback name is used. `<n>` counts the other fires in the window. The part after the name is left out when there are no other fires.
- In the report text, `<title>` falls back to «Арена» and `<athlete>` to «Атлет» when blank.

## Telegram and push

- Telegram: with `APP_LINK_BASE_URL` set, each athlete message has the button «Открыть в приложении» to `<base>/open/arena/<leaderboard_id>`. Without it there is no button. If Telegram refuses the message because of the button (400), it is sent without it ([notifications.md](notifications.md#telegram-outcomes)). The report message has no button.
- Push: the payload has `type` (the event type), `route` `/arena/<leaderboard_id>` and `leaderboard_id`. The alert holds the title, the names and the place or the count, never a score or a note. Push has no button.

## Hidden results

- A hidden result takes no place, so it overtakes nobody and is not overtaken. A pending overtaken row for a hidden athlete is skipped (`no result`), and one whose other athlete is hidden is skipped (`other athlete gone`).
- Fires on a hidden result are not counted in fire messages. A pending fire message with no fire left outside hidden results is skipped (`no reactions`). A fire cannot be put on a hidden result.
- A hide closes every open report on the result, so a pending `leaderboard_reported` row for it is skipped (`no open report`).
- Hiding and unhiding write no message to the athlete.

## See also

- [notifications.md](notifications.md): channels, delivery, retention
- [leaderboards.md](leaderboards.md): results, fires, ranking
- [leaderboard-moderation.md](leaderboard-moderation.md): hides, reports and the admin queue
- [environments.md](../environments.md): `APP_LINK_BASE_URL`
