# Project status

Lists only **implemented** features, aligned with code. Plans are added as work begins.

## Implemented

| Feature | Link |
| ------- | ---- |
| Exercise blocks in a program day (single / groups, merge, move, copy, duplicate, format settings) | [features/program-blocks.md](features/program-blocks.md) |
| Per-client block visibility (`block_key`, client list on block) | [features/program-block-visibility.md](features/program-block-visibility.md) |
| Leaderboard on a program block (Arena): trainer switches it on, athletes enter one result, see the ranking and put fires (`/client/leaderboards`, `/client/leaderboard-results/{result_id}/reaction`, `/trainer/programs/{program_id}/leaderboards`) | [features/leaderboards.md](features/leaderboards.md) |
| Arena moderation: trainer hides a result, athletes report results, trainer and admin close reports (`/trainer/leaderboard-results/{result_id}/hide`, `/client/leaderboard-results/{result_id}/reports`, `/admin/leaderboard-reports`) | [features/leaderboard-moderation.md](features/leaderboard-moderation.md) |
| Trainer notes in a program day (`note` block; a day without exercises is a rest day in the bot, the app and analytics) | [features/program-blocks.md](features/program-blocks.md) |
| Infrastructure (health, config, slog, CORS, proxy) | [features/health.md](features/health.md), [architecture.md](architecture.md) |
| Public app config (`GET /app/config`: minimum app versions and feature flags from env, no database) | [features/app-config.md](features/app-config.md) |
| Auth (refresh, logout, me, rate limit) | [features/auth.md](features/auth.md) |
| Google and Apple sign-in for the mobile app (client account, refresh token in the body, Apple return address for Android) | [features/auth.md](features/auth.md) |
| Become a trainer (`POST /auth/me/trainer`: trainer role next to `client`, accepted terms version and time) | [features/auth.md](features/auth.md) |
| Telegram link for app clients (`/start link` code in the bot, `POST /auth/telegram/link`, `telegram_linked` in `/auth/me`) | [features/auth.md](features/auth.md) |
| Account deletion in the app (`DELETE /auth/me`; a client, or a trainer without business data; admins and trainers with data refused; an Apple sign-in is revoked at Apple before the delete) | [features/account-deletion.md](features/account-deletion.md) |
| Admin (separate role from trainer; global exercises, plans, Arena report queue, view-only otherwise) | [features/admin.md](features/admin.md) |
| Trainer plans (free/advance/elite, quotas, read-only, admin grant, `/plans`, subscription in `/auth/me`) | [features/subscriptions.md](features/subscriptions.md) |
| Exercises (global + trainer, scope, quota, soft delete) | [features/exercises.md](features/exercises.md) |
| Programs (CRUD, publish, discard-unpublished, versions, assignments, sync) | [features/programs.md](features/programs.md) |
| Program assignment to client | [features/trainer-clients.md](features/trainer-clients.md) |
| Trainer-to-client invites (Telegram deep link; the app accepts the same invite with `POST /client/invites/accept` and lists its trainers with `GET /client/trainers`) | [features/trainer-invites.md](features/trainer-invites.md) |
| Telegram bot: /start, accept, menu, program, mark workouts, push (phases 1 to 5) | [features/telegram-bot.md](features/telegram-bot.md), [features/workout-completions.md](features/workout-completions.md) |
| Notifications: outbox written with each change, background sender with retries and expiry, client settings per category (`GET`/`PUT /client/notification-settings`), Arena notices (new leaderboard, overtaken, fires), the trainer's report message (Telegram) | [features/notifications.md](features/notifications.md), [features/leaderboard-notifications.md](features/leaderboard-notifications.md) |
| iOS push: device registration (`PUT`/`DELETE /client/push-devices/{installation_id}`), APNs sender with Telegram as the fallback | [features/push-devices.md](features/push-devices.md), [features/notifications.md](features/notifications.md) |
| Mark program days (day_key, cycle, completion log) | [features/workout-completions.md](features/workout-completions.md) |
| Trainer analytics (client: progress/activity/feed; programs: aggregates, drop-off, week matrix) | [features/trainer-analytics.md](features/trainer-analytics.md) |
| Client stats page signed from Telegram (`GET /client/analytics`, button «📊 Статистика») | [features/client-analytics.md](features/client-analytics.md) |
| Client app: program from one trainer, mark a day done, stats by token (`GET /client/trainers/{trainer_id}/program`, `.../completions`, `.../analytics`; source `app`) | [features/client-app.md](features/client-app.md) |
| Client completion history: marks from all trainers and both sources by date range, one mark by id (`GET /client/completions`, `GET /client/completions/{completion_id}`) | [features/client-app.md](features/client-app.md) |
| Client day stickers: a personal note per calendar day, list by range, only the author sees it | [features/client-stickers.md](features/client-stickers.md) |
| Profile photo: upload from the app (`PUT`/`DELETE /client/avatar`), signed photo links with the Telegram photo as fallback, admin removal | [features/user-avatar.md](features/user-avatar.md) |
| Client sharing of health data with a trainer (`PATCH /client/trainers/{trainer_id}/sharing`, `shares_health` in `GET /client/trainers`) | [features/client-app.md](features/client-app.md), [features/client-health.md](features/client-health.md) |
| Client health totals: the phone syncs one row per day (`PUT`/`GET`/`DELETE /client/health/daily`), the trainer reads them while sharing is on (`GET /trainer/clients/{client_user_id}/health`) | [features/client-health.md](features/client-health.md) |
| Trainer responses to workout results (comment + push to Telegram) | [features/workout-comments.md](features/workout-comments.md) |
| OpenAPI contract + apicheck | [architecture.md](architecture.md), `api/openapi.yaml` |
| Error body with a stable `code` next to `message` on every error except the `503` of `GET /health/ready` (status-based default, specific codes for sign-in, Telegram link, invites, program assignment, analytics, quota) | [features/auth.md](features/auth.md), [features/trainer-invites.md](features/trainer-invites.md), [features/subscriptions.md](features/subscriptions.md), [api-endpoints.md](../.claude/rules/api-endpoints.md) |
| CI/CD (`make check-ci`, Deploy Hook stage, migrate preDeploy) | [environments.md](environments.md), [maintenance.md](maintenance.md) |
| sqlc store + integration tests | `internal/db/` |
| Render stage (Blueprint) | [environments.md](environments.md), [`render.yaml`](../render.yaml) |
| Garbage cleanup (one-row assignments, auto version purge, orphaned block visibility rules and leaderboards, invites, stale Redis, janitor) | [features/garbage-cleanup.md](features/garbage-cleanup.md) |

_Migrations: version 45 (`./scripts/migrate-check.sh`)._

