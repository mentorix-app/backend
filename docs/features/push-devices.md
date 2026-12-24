# Push devices

**Status:** implemented (device registration, APNs sender, Telegram fallback)  
**Code:** `internal/notification/devices.go`, `internal/notification/handlers.go` (device routes), `internal/notification/push.go`, `internal/apns/client.go`, `db/queries/push_device.sql`, `db/migrations/000041_push_devices.up.sql`

## Purpose

Each iPhone app installation registers itself for push notifications under the signed-in account. The server keeps one row per installation with the APNs device token. Notifications of the account go to its active rows (see [notifications.md](notifications.md)). Any signed-in user may register a device, whatever the role.

## Registration

- The app registers with `PUT` on the installation path and removes the row with `DELETE` on the same path. The contract is in [api/openapi.yaml](../../api/openapi.yaml).
- A `PUT` stores the installation for the caller and sets its last-seen time to now. Each `PUT` moves that time forward, and the time decides whether the device is active.
- A `DELETE` removes the row when it belongs to the caller. It answers `204` also when the caller has no such row.
- A user keeps at most 10 devices. A registration removes the least recently seen others beyond that, and the device being registered always stays.
- A `PUT` for an account that no longer exists answers `404 user_not_found`.
- The body is checked before anything is stored: iOS only, environment `sandbox` or `production`, a hex device token (stored in lower case), and length limits for the app version and the locale. An empty locale is stored as `ru`.

## Lifecycle

- Phone changes account. A `PUT` for an installation that belongs to another account moves the row to the caller. The phone then receives only the caller's notifications.
- Token taken over. A `PUT` removes every other row with the same token in the same environment, whichever account owns it. A reinstall that keeps its token replaces its old row this way.
- Reinstall with a new token. The old row keeps the old token. It is removed when Apple reports that token as dead during a send, or it stops being used after 30 days without a `PUT`.
- Logout everywhere. `POST /auth/logout-all` removes all rows of the caller in the same transaction that revokes the refresh sessions. The transaction locks the user row first.
- Logout. `POST /auth/logout` does not touch devices. See [Limits](#limits).
- Telegram link merge. The rows of the app account move to the surviving Telegram account ([auth.md](auth.md)).
- Account deletion. The rows go with the user, by cascade ([account-deletion.md](account-deletion.md)).
- Dead token. A `BadDeviceToken` answer, or a 410 whose time is at or after the last registration, removes the row. Either delete is skipped when the phone registered again after the send read it. The answers are listed in [notifications.md](notifications.md#apns-answers).
- 30 day window. A row whose last-seen time is older than 30 days is not used for sending. The row stays in the table. No job prunes these rows; only the events above remove them.

## Limits

- Logout without DELETE. `POST /auth/logout` revokes the refresh token and nothing else. If the app does not send `DELETE` for its installation on logout, the phone keeps the registration of the previous account. That account's notifications keep arriving on the phone until another account registers the phone, or the account is removed. The app must send `DELETE` on logout.
- Both channels, rarely. A message can reach a phone by push and by Telegram. The cause and the conditions are in [notifications.md](notifications.md#delivery-guarantees).
- Access token after logout-all. An access token stays valid until it expires (`ACCESS_TTL_MINUTES`, 15 by default), and logout-all does not end it. A phone that sends `PUT` with such a token right after logout-all registers again. The app should register only after a successful token refresh or sign-in.
- Stale rows. Rows of phones that stopped registering stay in the table until one of the events above removes them. Sends skip rows not seen for 30 days, and nothing else cleans them up. The 10 device cap applies at registration only, so a Telegram link merge can leave more than 10 rows until the next registration.

## APNs

- Each device row names its environment. The sender uses one of two fixed Apple hosts, production or sandbox, and the topic is the iOS bundle id.
- The provider token is an ES256 JWT signed with the team's `.p8` key. Its issuer is the team id and its key id is the key id from the configuration. The token is renewed after 45 minutes. If Apple answers `ExpiredProviderToken`, the sender signs a new token and sends once more, but only when the token is at least 20 minutes old; a younger one makes the answer a configuration error.
- A request that cannot be built or whose token cannot be signed is a configuration error, not a missing answer.
- Every request sets the push type `alert`, priority 10, an expiration time (the row's creation time plus 48 hours for program events, 7 days for trainer replies), and the row id as both `apns-id` and `apns-collapse-id`. A repeated push for a row replaces the first one on the phone.
- The HTTP/2 connection sends a ping after 30 seconds without traffic and is closed when the ping gets no answer within 5 seconds.
- Errors from the client never include a device token, the provider token or a key.
- Configuration is in [environments.md](../environments.md). A send is not retried by the client, except for the one resend after a token renewal; the worker decides on retries.

## See also

- [notifications.md](notifications.md): channel choice, Apple's answers, what a push contains
- [auth.md](auth.md): logout, logout-all and the Telegram link merge
- [account-deletion.md](account-deletion.md): what goes with the account
