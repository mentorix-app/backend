# Programs

**Status:** implemented  
**Code:** `internal/program/`

## Purpose

Trainer program templates: weeks → days → blocks → exercises; publish creates frozen `program_versions`.

## Database

`programs`, `program_weeks`, `program_week_days`, `program_week_day_blocks`, `program_week_day_block_exercises`, `program_versions` (+ version tree), `program_assignments`.

## API

Contract: `api/openapi.yaml` (Programs tag).

Rules that are not obvious:

- `POST /programs` → `draft`, empty `name`, week 1 with **7 empty days** automatically.
- `PUT …/reorder` (weeks, days, blocks, exercises in block): body is **complete** ordered sibling id list (each exactly once); partial list → 400 `invalid reorder: … count mismatch`.
- Text limits (characters, not bytes), over the limit → `400`: program `name`, `name_ru` 1000; program `description`, `description_ru` and block / block exercise `instruction` 5000. `page` above 100000 → `400`.
- Statuses: `draft` → `published` → `archived`; no `published` → `draft`.
- Publish from `archived` — status change only, no new version.
- **Training day and rest day.** A training day is a day with at least one block that holds an exercise. A day with no blocks, or with only notes or empty blocks, is a rest day ([program-blocks.md](program-blocks.md) § Notes). Counters, progress, completion and the Telegram bot use this definition: `training_days_count` in `Program` / `ProgramDetail` (in list from SQL, in `GET /programs/{id}` from loaded weeks), the analytics ([trainer-analytics.md](trainer-analytics.md)), marking a day ([client-app.md](client-app.md)).
- Publish (draft): validate name/category/difficulty, ≥1 week; each block with exercises is a valid `single` (1 exercise) or group (≥1 exercise); a `note` has no exercises and 1 to 1000 characters of text; every week has at least one training day; every training day has a shared block with exercises ([program-block-visibility.md](program-block-visibility.md)); `sets`/`reps` optional (`null`/omit); when present, string format: digits only (`3`), single `/` (`5/4`), or single `-` (`3-6`).
- Published: in-place edit + `has_unpublished_changes`; publish-update → new version; discard-unpublished → revert working copy to latest version (clients and frozen versions unchanged; `day_key` preserved, week/day/block ids new). Block format settings (`rounds`, `duration_sec`, `time_cap_sec`, `work_sec`, `rest_sec`) are frozen with the version and restored by discard; the version fingerprint covers them, so changing one sets `has_unpublished_changes`. The pre-deploy step `cmd/refresh-fingerprints` recomputes stored fingerprints ([environments.md](../environments.md)). Program responses carry `day_key` on every day.
- Trainer sees their own; admin sees all, **read-only**: any mutation by non-owner → `403`.
- Plan quota on active programs (draft+published): create draft and re-publish from archive → `409 quota_exceeded` if limit filled; mutations of existing blocked on exceeded (read-only after downgrade); archive/delete always allowed. See [subscriptions.md](subscriptions.md).
- Structure edits that count first (add/delete week, add/delete day) and publish run under the program row lock: concurrent requests cannot remove the last week or day, exceed 7 days, or duplicate numbers. A second concurrent publish answers like a sequential repeat (`409` invalid status transition for a draft, `422` no unpublished changes for publish-update).
- `DELETE /programs/{id}` — assignments and soft delete in one transaction; already deleted → `204`.
- `POST /programs/{id}/assignments/sync` — owner only (`created_by`); admin without ownership → `403` (like assign). A program with no published version answers `422 program_not_published`; an empty selection answers `422 unprocessable_entity`. After sync — auto-cleanup unused versions.
- **Sync and the client.** Each assignment moves in its own transaction, together with its `program_synced` notification ([notifications.md](notifications.md)). The move applies only if the row still has the program and version the sync read, and the client's user row is still there; otherwise the assignment is re-read. An assignment is skipped with no message when it is not active, belongs to another program, is already on the latest version or ahead of it (another sync was faster), or is gone. Gone covers a cleared assignment, a client who was deleted, and a deleted program. A reassignment during a sync makes the assignment `wrong_program` (the reassignment itself sent `program_assigned`). The client moves to the version the sync read as latest; a publish during the sync is picked up by the next sync. If one assignment keeps changing across three reads, the whole request fails: the assignments before it stay synced and keep their messages.

## See also

- [program-blocks.md](program-blocks.md) — blocks in day
- [trainer-clients.md](trainer-clients.md) — client assignment
