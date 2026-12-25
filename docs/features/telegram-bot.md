# Telegram bot (client)

**Status:** implemented (MVP, phases 1 to 5)  
**Code:** `internal/telegrambot/` (incoming updates), `internal/notification/` and `internal/telegramnotify/` (outgoing messages)

## Purpose

Client interface in Telegram: accept invite, menu, view program, mark workout day («Тренировка выполнена»), notifications on assignment, program update and trainer reply.

## Design

- Invites use deep links only (`inv_<token>`), no `@username` entry.
- Accept via `/start inv_<token>` calls `trainerclient.Service.AcceptInvite` in-process; the new user's name is cleaned on save ([display name](auth.md#display-name)); saves Telegram profile photo (`avatar_file_path`) if present. The photo is a fallback: a photo the user uploaded in the app is shown first ([user-avatar.md](user-avatar.md)).
- `/start link` (sent by the app's "link Telegram" action) answers with a one-time code for [linking this Telegram to an app account](auth.md): the code on its own line in monospace, valid 10 minutes, to be typed into the Mentorix app, with a line not to share it. A code is issued only to a person writing in a private chat; in a group, from a bot account or without a sender the bot issues nothing and asks to write to it in private messages. If a code cannot be created (Redis down) the bot asks to try later and logs the error. Any other `/start` argument, including `inv_<token>`, behaves as before.
- Avatar updates when the user sends a message if they've changed their photo; the check runs at most once a day per Telegram user (Redis, in-memory without Redis). If Redis fails, the check is skipped for that message.
- **Webhook** on API (`POST /telegram/webhook`) runs in the one Render Web Service. The notification worker runs in that process too; there is no separate service.
- Library: `go-telegram-bot-api/v5` (see [architecture.md](../architecture.md)).
- Menu: reply keyboard («Программа», «Тренеры», «Помощь») plus inline buttons for trainer selection and program navigation, plus «Статистика» when `CLIENT_ANALYTICS_PAGE_URL` is set.
- **Active trainer** stored in Redis (`active_trainer` key; see [redis-naming.md](../../.claude/rules/redis-naming.md)).
  - After accepting an invite, the active trainer is set to the trainer from the invite.
  - With multiple trainers, the client picks an active one in «Тренеры» (inline); after selection, one message shows the active trainer and program.
  - With one trainer, selection is hidden; they're active by default.
  - No active trainer (2+ trainers, Redis key missing or stale): «Тренеры» still shows the list with inline selection; «Программа» asks to pick a trainer in «Тренеры».
- **Program view:** summary, then inline week selection, then inline day selection, then exercises for the day. A week gets a button only if it has a training day. A day gets a button if it is a training day or has a note with text; a day with no blocks stays hidden. A notes-only day is a rest day: its button reads «День N · отдых», and it opens as «Отдых» with its notes and the navigation buttons, with no completion button. Counters and the next-week choice use training days only. Publish refuses a week without a training day, so every week of a published program has a button. A week with all workouts done shows «✅ Неделя N»; in day selection, «✅ День N». On the day screen: «Тренировка выполнена» or «✅ Тренировка выполнена»; «Следующий день» or «Следующая неделя»; the last day has no navigation buttons. Marking a workout is described in [workout-completions.md](workout-completions.md).
- **Typed workout result:** while a result is pending, a transient error loading the program (for example a database failure) keeps the pending state and answers with the generic error text, so the user can send the result again. Pending state is cleared only when the program is confirmed missing, the day no longer matches, or the assignment changed: the pending `completion_cycle_id`, `program_version_id` or `program_assignment_id` differs from the current one (reassignment, sync). The user gets the «section not found» text and nothing is recorded. The «Тренировка выполнена» button shows the same error text on a transient failure instead of «no program».
- **Block visibility:** clients see only blocks they can access; see [program-block-visibility.md](program-block-visibility.md). The `trainerclient.clientProgramView` calls `program.GetVersionDetailForClient`, which fetches the version and removes blocks the client cannot see. The `day_snapshot` created when marking a workout comes from the already-filtered day, so hidden blocks never enter the log.
- Arena in the day message: a block whose leaderboard the client takes part in starts with `🏆 <title>`. With `APP_LINK_BASE_URL` set, each such leaderboard gets a button «Открыть Арену в приложении» above the day's other buttons. With several, the label starts with the title, and a repeated title is numbered. The leaderboards are read beside the day, so they never enter a completion snapshot. If Telegram refuses that message (400), it is sent once more with the day's other buttons, and as plain text only if that fails too. Any other error sends the day as plain text with the menu, without its inline buttons.

## Notifications (outgoing)

Six events for clients. Each one is written to the notification outbox in the transaction of the change that caused it, and the API's worker sends it to the client's iPhone when the client has an active device, otherwise to Telegram, so the request never waits for either. Nothing is sent to Telegram without `BOT_TOKEN`, and a client can switch each category off. Channels, delivery, retries, skips and retention are in [notifications.md](notifications.md); the Arena events are in [leaderboard-notifications.md](leaderboard-notifications.md).

| Event | Trigger |
| ------- | ------- |
| Program assigned | `PUT /trainer/clients/program-assignment` with `program_id` and `client_user_ids` |
| Program updated | `POST /programs/{id}/assignments/sync`, assignment moves to `synced` |
| Workout commented | `POST /trainer/clients/{client_user_id}/completions/{completion_id}/comments`; see [workout-comments.md](workout-comments.md) |
| New leaderboard | `PUT /programs/{id}/weeks/{week_id}/blocks/{block_id}/leaderboard` creates a leaderboard on a block; sent 5 minutes later to each participant |
| Overtaken in the Arena | another athlete's `PUT /client/leaderboards/{leaderboard_id}/result` moves this athlete to a worse place |
| Fire on a result | `PUT /client/leaderboard-results/{result_id}/reaction` on the athlete's result |

A trainer gets one Telegram message: a report on a result, sent once while the result has an open report ([leaderboard-notifications.md](leaderboard-notifications.md#reports)).

No notification for: program removal (`program_id: null`), invite acceptance (welcome shown in bot), a client that a sync skipped ([programs.md](programs.md)), a leaderboard switched on again, renamed or copied.

## Menu

| Button | Behavior |
| ------ | --------- |
| «Программа» | Summary, then inline week selection → day selection → exercises; on day screen: mark workout, «Следующий день» or «Следующая неделя» |
| «Тренеры» | 1 trainer: card; 2+: list with inline selection for active trainer |
| «Статистика» | Inline URL button to the client's analytics page; link valid 30 minutes — [client-analytics.md](client-analytics.md) |
| «Помощь» | Help text |

Format for «Программа» and «Тренеры»: icons in header (`📅` or `👤`, `💪`, `📆`); exercises shown as `🏋 name - 3x8` with instructions in italics. Group blocks show a type icon and label (`⏱ EMOM:`, `🔁 AMRAP:`, `🏁 For Time:`, `⚡ Интервалы:`, `📉 Чиппер:`, `🔗 Суперсет:`, `🎯 Skill Work:`, `🦾 Сила:`, `🏃 Кондишн:`, `🤸 Гимнастика:`, `🏅 Тяжёлая атлетика:`), block instructions, and exercises labeled `А.` and `Б.`. When a group block has format settings, a bold line follows the heading, for example `⏱ EMOM:` then `*10 раундов*`, or `*8 раундов · работа 20 с / отдых 10 с*` under `⚡ Интервалы:`; the instruction comes after it, and a blank line separates this top part from the exercises. Which type takes which setting is in [program-blocks.md](program-blocks.md). «Тренеры» shows a trainer card `👤 Тренер:` plus `💪 Программа:`; with multiple trainers, a `✓` marks the active one, with inline selection. A trainer note (`block_type: note`) is shown as `📝 ` and its text, in plain text with its line breaks, in its place among the blocks; a rest day with notes starts with the line «Отдых». A day longer than Telegram's message limit goes out as several messages, split between blocks (inside a block, between lines), and the buttons come with the last one.

If no program is assigned: «<trainer name> пока не назначил программу». If the program has no training day (a day with an exercise): «<trainer name> пока не добавил тренировочные дни в программу». In both cases, the trainer's display name is substituted.

## Webhook (Render)

Stage URL: `https://mentorix-api-stage.onrender.com/telegram/webhook` (see [`render.yaml`](../../render.yaml)).

| Method | Path | Purpose |
| ----- | ---- | ---------- |
| POST | `/telegram/webhook` | Updates from Telegram (verified with `X-Telegram-Bot-Api-Secret-Token`) |

The API starts without contacting Telegram: the bot clients are built without a `getMe` call and the webhook route is mounted immediately. `setWebhook` runs in a background goroutine that retries every 30 seconds until it succeeds or the process stops, logging each failed attempt as a warning. A slow or unreachable Telegram never blocks or stops the API.

A Bot API request URL contains the bot token. The shared client (`telegram.NewBotAPI`) removes the URL from the errors of its calls, so they are safe to log. Code that calls Telegram with its own HTTP request (`setWebhook`, file download) must pass the error through `telegram.StripURL`.

Every Telegram HTTP call (Bot API, `setWebhook`, avatar file download) uses one shared client with a 10 second timeout. `setWebhook` keeps pending updates (`drop_pending_updates: false`), so messages sent while the API restarts are delivered afterwards.

## Phases

| # | Content | Status |
| - | ---------- | ------ |
| 1 | Invites backend | done — [trainer-invites.md](trainer-invites.md) |
| 2 | Bot: `/start`, accept, menu | done |
| 3 | Read API program + screens | done |
| 4 | Push on assignment / sync | done |
| 5 | Client marks workout day | done — [workout-completions.md](workout-completions.md) |

## Env (API on Render)

| Variable | Required | Purpose |
| ---------- | ----------- | ---------- |
| `BOT_TOKEN` | for Telegram messages or webhook | Telegram Bot API; without it the bot is off and no Telegram message is sent (rows for clients without an iPhone expire unsent); required when `BOT_WEBHOOK_URL` is set |
| `BOT_WEBHOOK_URL` | no | `https://<host>/telegram/webhook`; without it outgoing messages still go out and incoming updates are not handled |
| `BOT_WEBHOOK_SECRET` | with `BOT_WEBHOOK_URL` | Secret for Telegram header |
| `TELEGRAM_BOT_USERNAME` | yes | Invite URL |
| `REDIS_URL` | yes | Active trainer storage |
| `CLIENT_ANALYTICS_PAGE_URL` | no | Enables «Статистика» button; empty = no button |
| `APP_LINK_BASE_URL` | no | Base of the app pages; with it, Arena messages and the day message get «Открыть в приложении» / «Открыть Арену в приложении» buttons; empty = no buttons ([environments.md](../environments.md)) |

## See also

- [trainer-invites.md](trainer-invites.md)
- [notifications.md](notifications.md)
- [environments.md](../environments.md)
