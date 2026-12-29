# Profile photo

**Status:** implemented  
**Code:** `internal/avatar/` (signed URL, upload processing, storage), `internal/avatarhttp/` (routes), `internal/admin/` (removal), `internal/auth/` (`avatar_url` in `/auth/me`), `internal/trainerclient/` and `internal/analytics/` (`avatar_url` in lists), `cmd/api/main.go` (body limit)

## Purpose

A user can set a profile photo in the app. The server stores it as a 512x512 JPEG. A user without an uploaded photo shows the Telegram profile photo instead, when the Telegram bot has saved one.

## Upload

`PUT /client/avatar` replaces the caller's photo. The bearer token is required, no role is. The body is the raw image, not JSON.

- `Content-Type` must be `image/jpeg`, `image/jpg` (a common alias, stored as JPEG like `image/jpeg`) or `image/png`; parameters and letter case do not matter. The bytes must be of the declared type. Another type answers `415 unsupported_media_type` and the body is not read.
- The body is at most 5 MiB (5242880 bytes); a larger one answers `413 payload_too_large`. The route has its own limit. The server-wide limit of 1 MB skips exactly the matched route `PUT /client/avatar` (`avatarhttp.SkipGlobalBodyLimit`, used in `cmd/api/main.go`), not any URL that happens to match. The token is checked before the body is read.
- Each side is 1 to 2048 pixels, and width times height is at most 2048 * 2048 pixels. Anything else answers `400 bad_request`. The size is read from the header before the image is decoded.
- A file that does not decode, is truncated or is damaged answers `400 bad_request`.
- A body that cannot be read to the end (the client disconnects or times out) or a cancelled request answers `400 bad_request` too. Neither is logged as a server error.
- Processing: the centre square is cropped, scaled to 512x512 (`golang.org/x/image/draw`, CatmullRom), and transparent pixels are placed on white. The result is encoded as JPEG at quality 85. If it is over 300 KiB, quality 75, 65 and 50 are tried in turn. If none fits, the answer is `400 bad_request`.
- Metadata: re-encoding drops EXIF, XMP and every other metadata block.
- Orientation: EXIF orientation is not applied. The app crops and compresses the photo on the device, which writes the orientation into the pixels. A photo sent without that step can be shown rotated.
- Concurrency: at most two uploads are in progress at the same time. The slot is held while the body is read, decoded and encoded, which bounds the memory the raw bodies and decoded images take on a 512 MB instance. A further upload waits for a free slot and gives up when its request ends.
- Storage: one photo per user. A new upload replaces the old row. `etag` is the hex SHA-256 of the stored JPEG.
- Answer: `200` with `{"avatar_url": "..."}`, the signed URL of the new photo (see [Links](#links)).
- No rate limit per user.

Other errors: `401` (`missing_authorization` or `invalid_token`), `404 user_not_found` when the token belongs to an account that no longer exists, `500 internal_error` otherwise.

`DELETE /client/avatar` removes the caller's uploaded photo. It answers `204` also when there is none. The Telegram photo, if any, shows again.

## Serving

The photo is public through a signed link: the signature in the query is the credential, because an `<img>` tag cannot send a bearer token.

| Route | Use |
| ----- | --- |
| `GET /users/{user_id}/avatar` | Path of the links issued now |
| `GET /trainer/clients/{client_user_id}/avatar` | Path of the links issued before the upload existed; same handler and checks |

Query parameters: `exp` (Unix time), `sig` and `v`.

- `sig` is an HMAC-SHA256 with `JWT_SECRET` over `avatar:`, the user id and `exp`. A link is valid for 24 hours.
- `v` is the first 16 characters of the etag. It is not signed, and it changes with every upload, so a client cache keyed by URL never keeps an old photo after a replacement. The path is not signed either, so one signature works on both paths.
- A missing, malformed or expired `exp`, or a wrong `sig`, answers `401`. A `user_id` that is not a UUID answers `400`.

The answer, in order:

1. Uploaded photo: `200`, `Content-Type: image/jpeg`, `ETag: "<etag>"`, `Cache-Control: private, max-age=86400`. When `If-None-Match` names the etag (weak comparison, `*` matches), the answer is `304` with the same headers, and the image is not read.
2. Telegram photo, when no uploaded photo exists: streamed from Telegram with `Cache-Control: private, max-age=3600`. This needs `BOT_TOKEN`; without it the step is skipped. A file Telegram no longer has answers `404`, and a failed download answers `502`.
3. Otherwise `404`.

The uploaded `200` and `304` and the Telegram fallback send `X-Content-Type-Options: nosniff`, so a browser does not sniff the bytes into another type.

## Links

`avatar_url` is `""` when the user has neither an uploaded photo nor a Telegram photo. Otherwise it is the relative signed URL above. An uploaded photo counts even when there is no Telegram photo, and the uploaded photo is the one served.

| Response | Photo of |
| -------- | -------- |
| `GET /auth/me`, `PATCH /auth/me` (`avatar_url`) | the caller |
| `GET /client/trainers` (each item) | the trainer |
| `GET /trainer/clients` (also the admin list) | the client |
| Trainer analytics responses that show a client | the client |

## Admin removal

`DELETE /admin/users/{user_id}/avatar` (admin role) removes the user's uploaded photo, as moderation. It answers `204` also when there is none. The Telegram photo, if any, shows again. Nothing stops the user from uploading again. Each removal writes one info log line with the admin's and the target's user ids; no image data is logged.

## Account deletion

`mentorix.user_avatars` cascades from `users`, so the photo is deleted with the account in the same transaction. It does not block the deletion ([account-deletion.md](account-deletion.md)).

## Telegram link merge

When a Telegram links to an account that already exists, the empty app account is deleted (see [auth.md](auth.md)). Its uploaded photo moves to the Telegram account in the same transaction. When both accounts have a photo, the one with the later `modified_at` stays whole. On equal times the Telegram account's photo stays. The moved photo shows wherever the Telegram account's photo shows. A refused link moves nothing.

## Storage

Table `mentorix.user_avatars`, added by migration `000039_user_avatar_and_sharing`:

| Column | Content |
| ------ | ------- |
| `user_id` | Primary key, references `users` with `ON DELETE CASCADE` |
| `content_type` | Always `image/jpeg` (CHECK) |
| `image` | The JPEG bytes, 1 byte to 300 KiB (CHECK) |
| `width`, `height` | 512 (CHECK: both above zero) |
| `etag` | Hex SHA-256 of `image` (CHECK: not empty) |
| `created_at`, `modified_at` | Timestamps; `modified_at` moves on every replacement |

The image never leaves the database except through the photo route. The lists read only `etag` (a `LEFT JOIN`), so they stay small.

## Not covered

Hiding a photo or blocking a re-upload, formats other than JPEG and PNG (GIF, WebP, HEIC), a per-user upload limit.

## See also

- [telegram-bot.md](telegram-bot.md): saves the Telegram photo this feature falls back to
- [client-app.md](client-app.md): the app's trainer list with `avatar_url`
- [admin.md](admin.md)
