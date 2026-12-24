# Architecture

## Model

- **Go monolith:** single deployment with REST (Echo v4), PostgreSQL, and Redis.
- Auth built in Go and Postgres (no Supabase).
- **Background work:** the notification worker runs inside the API process and reads a PostgreSQL outbox table. There is no queue service and no separate worker ([features/notifications.md](features/notifications.md)).

## Tech stack

| Area | Choice |
| ---- | ------ |
| HTTP | Echo v4 |
| Database | PostgreSQL, schema `mentorix`, pgx + sqlc, golang-migrate |
| Cache/rate limits | Redis |
| Auth | JWT + opaque refresh (cookie or JSON body); Google and Apple ID tokens checked with go-oidc |
| Deployment | Render Blueprint ([`render.yaml`](../render.yaml)): stage from `main`; CI-gated Deploy Hook |
| iOS push | APNs HTTP/2 API called directly by `internal/apns`; provider token signed with golang-jwt ([features/push-devices.md](features/push-devices.md)) |
| Logs | `log/slog`, request ID |

Migrations: version **41**, checked by `./scripts/migrate-check.sh`.

## Layout

```text
cmd/api/           — REST + Telegram webhook + notification worker
cmd/janitor/       — one-off cleanup of stale rows
cmd/refresh-fingerprints/ — pre-deploy: rewrites stored program version fingerprints
internal/app/      — mounts all OpenAPI routes; shared by cmd/api and the contract test
internal/<feature>/ — domain
internal/db/sqlc/  — generated
db/migrations/     — SQL
db/queries/        — sqlc
api/openapi.yaml   — REST contract
```

**Telegram SDK:** `github.com/go-telegram-bot-api/telegram-bot-api/v5` is the de facto Go standard; alternatives are `telebot` (higher level) or raw HTTP (too low level).

**ID token verification:** `github.com/coreos/go-oidc/v3` checks signature, issuer and expiry of provider ID tokens, and the code matches the audience against `GOOGLE_CLIENT_IDS`. Alternatives were `google.golang.org/api/idtoken` (Google only, large dependency tree) and `golang-jwt` with a hand-written key fetch (more own code). go-oidc also fits Apple sign-in.

**Image processing:** profile photos are decoded and encoded with the standard library (`image/jpeg`, `image/png`) and scaled with `golang.org/x/image/draw`. Alternatives: `github.com/disintegration/imaging` (last commit 2020-12-18, last tag v1.6.2) and `github.com/h2non/bimg` (needs cgo and the libvips system library, which the build would have to provide). The chosen pair needs neither cgo nor a system package. Details in [features/user-avatar.md](features/user-avatar.md).
