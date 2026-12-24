# Garbage cleanup

**Status:** implemented  
**Code:** `internal/program/`, `internal/trainerclient/`, `internal/cleanup/`, `cmd/janitor/`

## Purpose

Auto-delete data that stops being needed after operations or by TTL.

## Assignments

- One `program_assignments` row per `(trainer_id, client_user_id)`.
- `assign` / `reassign` — `INSERT` or `UPDATE` the same row.
- `clear` (`program_id: null`) — `DELETE` the row.
- Migration `000019`: purge `cancelled`, unique without `WHERE status = 'active'`.

## Program versions

After `assign`/`reassign`/`clear`/`sync` — best-effort `CleanupProgramVersions` for affected programs: delete versions with no active assignments, except the latest version (highest `version_number`; skipped with reason `latest_version`) — new assignments and sync land on it. `DELETE /programs/{id}/versions/{version_id}` refuses the latest version too (`409`), and `can_delete` is `false` for it.

Deleting a client's account ([account-deletion.md](account-deletion.md)) does not run this cleanup. A version kept alive only by that client's assignment stays until the next `assign`, `reassign`, `clear` or `sync` of the program, or `POST /programs/{id}/versions/cleanup`; the janitor does not purge versions.

On `DELETE /programs/{id}` — one transaction (program row locked) deletes the program assignments and soft-deletes the program; after the commit, version cleanup runs best effort (an error there does not fail the request). The latest version stays.

## Block visibility rules (`program_block_clients`)

- `clear`/`reassign` (`SetClientProgramAssignment`) — in same transaction `DeleteProgramBlockClientsForClient` deletes client rows for **previous** `program_id` (not new).
- Orphaned rule — `block_key` that exists neither in working copy (`program_week_day_blocks`) nor in any saved version (`program_version_week_day_blocks`) of the program; both conditions required, versions because client may be assigned to a version working copy no longer points to.
- `PurgeOrphanProgramBlockClientsForProgram` (scoped) called from `CleanupProgramVersions` and from best-effort pass after `assign`/`reassign`/`clear`/`sync` — when a `block_key` might lose its last version.
- `PurgeOrphanProgramBlockClients` (global) — same without `program_id`, called from `cleanup.Run`. Data model and rules — [program-block-visibility.md](program-block-visibility.md).

## Leaderboards

An orphaned leaderboard (its `block_key` is in no working copy and no saved version) is deleted when it has no results, and switched off when it has some. The version cleanup runs this for one program, and `cleanup.Run` for all. Rules: [leaderboards.md](leaderboards.md#orphans-and-cleanup).

## Invites

On `POST /trainer/invites` — inline purge expired/consumed (7d grace) trainer invites.

## Notification outbox

Pending rows expire: program events after 48 hours, trainer replies after 7 days, as `skipped`. Finished rows (`sent`, `skipped`, `failed`) are deleted 30 days after creation. The API's notification worker does both, with no cron and no janitor. See [notifications.md](notifications.md).

## Redis

`mentorix:telegram:active_trainer:{id}` — `Delete` on stale in `resolveActiveTrainerID`, and after the Telegram's account is deleted ([account-deletion.md](account-deletion.md)).

## Janitor

`go run ./cmd/janitor`: purge stale `trainer_invites`, `auth_refresh_sessions` (30d), orphan `program_block_clients` (global, unscoped), orphan leaderboards (deleted without results, switched off with them).

Requires `DATABASE_URL` and a valid `JWT_SECRET` (at least 32 bytes), because it loads the full API config. Not scheduled (no cron in `render.yaml`, none in `.github/workflows/`) — safety net, not primary mechanism; block visibility rules are cleaned first by best-effort pass above.

## See also

- [trainer-clients.md](trainer-clients.md)
- [programs.md](programs.md)
- [trainer-invites.md](trainer-invites.md)
