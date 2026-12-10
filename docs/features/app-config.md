# App config

**Status:** implemented  
**Code:** `internal/appconfig/appconfig.go`, variables in `internal/config/config.go`, mounted in `internal/app/routes.go`  
**Contract:** `api/openapi.yaml`, tag `app`, operation `getAppConfig`

## Purpose

The mobile apps read this endpoint at start-up. It gives the oldest app build that may still run, per platform, and the feature switches the app honours. Operators set both with environment variables, so a version floor or a switch needs no app release.

## Access

Public: no token. It does not touch the database, so it answers the same way with or without a database pool. It also answers when the API runs without `DATABASE_URL`.

## Response

`GET /app/config` returns `200` with:

```json
{
  "min_supported_version": { "ios": "1.4.0", "android": "1.3.2" },
  "flags": {
    "arena_enabled": true,
    "health_enabled": true,
    "timers_enabled": true,
    "stickers_enabled": true
  }
}
```

- `min_supported_version.ios` and `min_supported_version.android` are `MAJOR.MINOR.PATCH` strings. When the variable is unset the value is `0.0.0`, so no build is refused.
- `flags` holds four booleans, one per feature area.

How the app uses it:

- If the installed build is older than the value for its platform, the app asks the user to update.
- A `false` flag hides the matching feature in the app.

## Variables

| Variable | Unset means | Accepted values |
| -------- | ----------- | --------------- |
| `MIN_SUPPORTED_VERSION_IOS` | `0.0.0` | `MAJOR.MINOR.PATCH`, digits only, e.g. `1.4.0` |
| `MIN_SUPPORTED_VERSION_ANDROID` | `0.0.0` | `MAJOR.MINOR.PATCH`, digits only, e.g. `1.3.2` |
| `FLAG_ARENA_ENABLED` | `true` | Go `strconv.ParseBool` forms: `1`, `t`, `T`, `TRUE`, `true`, `True`, `0`, `f`, `F`, `FALSE`, `false`, `False` |
| `FLAG_HEALTH_ENABLED` | `true` | same |
| `FLAG_TIMERS_ENABLED` | `true` | same |
| `FLAG_STICKERS_ENABLED` | `true` | same |

Surrounding spaces are trimmed. An empty value counts as unset.

Validation runs in `config.Load`. A version that does not match `MAJOR.MINOR.PATCH` or a flag that does not parse stops the start-up with an error that names the variable. Nothing is substituted for a bad value.

## Caching

Every `200` carries `Cache-Control: public, max-age=300`. Clients and shared caches may keep an answer for up to 300 seconds. A changed value therefore reaches an app that has already fetched the endpoint only after that window.

The values are read once at start-up. A change in the Render Dashboard redeploys the service, which reloads them.

## Failure behaviour

- A bad value makes `config.Load` fail, so the process exits and the API does not start.
- On Render, a deploy whose new instance does not start leaves the previous instance serving with the old values.
- Unset variables never fail: the endpoint answers with the defaults above.

## Changing the values on Render

The six variables are not in [`render.yaml`](../../render.yaml). Set them in the Render Dashboard for each environment, as with `GOOGLE_CLIENT_IDS` and the `APPLE_*` variables:

1. Open the service (for stage, `mentorix-api-stage`) and go to Environment.
2. Add or edit the variable, then save. Saving redeploys the service.
3. After the deploy, check `GET /app/config` returns the new value.

Locally, set the variable in `.env`. [`.env.example`](../../.env.example) lists all six, commented out as examples (its version values are not the defaults).

## See also

- [environments.md](../environments.md): environment variables and Render setup
- [status.md](../status.md): implemented features
