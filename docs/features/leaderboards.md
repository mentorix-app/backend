# Leaderboards (Arena)

**Status:** implemented (switch on, results, ranking, fires, hiding and reports)  
**Code:** `internal/leaderboard/` (athlete and trainer reads, result writes, ranking, score rules, fires in `reaction.go`, hiding and reports in `moderation.go` and `report.go`), `internal/program/store_block_leaderboard.go` and `handlers_leaderboard.go` (trainer settings, block rules, cleanup), `internal/cleanup/janitor.go`, `db/migrations/000042_block_leaderboards.up.sql`, `db/migrations/000043_leaderboard_reactions.up.sql`, `db/migrations/000044_leaderboard_moderation.up.sql`

## Purpose

A trainer puts a leaderboard on one block of a program, at once and without publishing. Each athlete who has the block in the assigned version enters one result and then sees the ranking. Without a result, the athlete sees only counts and photos.

## Tables

Defined in [db/schema.sql](../../db/schema.sql):

- `program_block_leaderboards`: one row per `(program_id, block_key)`; `disabled_at` set means switched off.
- `program_block_leaderboard_results`: one result per athlete; `rank_value` is the sort key, lower is better; `program_version_id` becomes `NULL` when its version is purged; `reactions_notify_at` is when the last fire message on it is or was due.
- `program_block_leaderboard_result_reactions`: one fire per athlete on a result (`reaction_type` is `fire`); `removed_at` set means taken back. Both foreign keys cascade, so a fire goes with the result and with the user.
- `program_block_leaderboard_hidden_clients` and `program_block_leaderboard_result_reports`: hides and reports ([leaderboard-moderation.md](leaderboard-moderation.md)).
- `program_block_leaderboard_participants`: a view that defines who takes part (below).

The key is `block_key`, so the leaderboard holds on every version that carries the block.

## Participants

An athlete takes part when the link with the trainer (`trainer_clients.status = 'active'`) and the assignment (`program_assignments.status = 'active'`) are active, the program is not soft-deleted, the block (by `block_key`) is in the assigned version, and there is no visibility rule for the block or a rule that names this athlete ([program-block-visibility.md](program-block-visibility.md)).

The view is the only definition. Every read and write takes participants from it. A test compares it with `program.FilterDetailForClient`, which applies the same rule to the program itself. A switched off leaderboard still has participants, because the trainer sees them. A blocked, reassigned or unpublished-block athlete is not a participant; their results stay in the table ([Reassignment and deletion](#reassignment-and-deletion)).

## Trainer settings

The routes are in [api/openapi.yaml](../../api/openapi.yaml) (`setProgramBlockLeaderboard`, `disableProgramBlockLeaderboard`). Setting and editing need the program owner, a program that is not archived, and no exceeded plan quota, under the program lock. Switching off needs only the owner: it works on an archived program and over the plan limit, because athletes keep seeing each other's results there.

- Title: trimmed, 1 to 60 characters, no control or format characters. Title and `score_type` are both required.
- A `note` block is refused with `400`.
- Saving a switched off leaderboard switches it on again, with its results. A `score_type` change is refused with `409 leaderboard_has_results` when any result exists, also for former participants and while the leaderboard is off. A title change is always allowed.
- Switching off sets `disabled_at` once; a repeat keeps the first time. The row and its results stay. Switching off a block with no leaderboard answers `204` and changes nothing. A block that is out of the working tree answers `404`.
- The program detail carries `leaderboard` on each working-tree block while it is on. Version views and day snapshots never carry it.

## What the athlete sees

Routes are under `/client/leaderboards`. They need a token and no role. A leaderboard that is off, does not exist, or where the caller is not a participant gives the same `404 leaderboard_not_found`. The list holds the caller's leaderboards, the latest result first, without paging.

A locked ranking (no result of the caller's) holds the card with the participant counts, the block with its exercises from the caller's version, `teaser_avatars` (`avatar_url` only, for the five athletes whose first submission is most recent), `locked: true`, `my_result: null` and `entries: []`. Nothing in it names another athlete: no name, result, place or user id. The list item adds `my_status`, `my_rank`, `my_score` and the top three entries once the caller has a result.

An open ranking holds the same card and block, with `teaser_avatars: []`, and:

- `entries`: every visible result, in rank order, with `rank`, `result_id`, `user_id`, `display_name` (the stored name, cleaned on save, see [auth.md](auth.md#display-name); not cut in the response), `avatar_url`, `score` and `is_me`. Athletes without a visible result are counted, not listed.
- `my_result`: the caller's rank, score, note, times and `hidden` (`null`, or `hidden_at` and the reason).

A hidden result is missing for every other athlete. It has no row in `entries` and no place, and it is left out of `top`, `teaser_avatars`, `last_result_at` and `submitted_count`. `participants_count` still counts its athlete. Reactions and reports on it answer `404`. Its author sees the ranking without an own row: `my_status` is `hidden`, `rank` in `my_result`, `my_rank` and `previous_rank` are `null`, and fires the author gives still work.

## Scoring and ranking

The score type decides which fields an athlete fills. Every listed field is required and every other field must be absent. The ranges are checked in Go (`internal/leaderboard/score.go`).

| Score type | Fields and range | Better |
| --- | --- | --- |
| `time` | `time_sec` 1 to 86400 | lower |
| `time`, `is_capped` | `reps` 0 to 100000, on a block with a time cap | more reps rank above every finishing time |
| `rounds_reps` | `rounds` 0 to 1000, `reps` 0 to 9999 | more rounds, then more reps |
| `reps` | `reps` 1 to 100000 | more |
| `load_kg` | 0.25 to 1000, in steps of 0.25 | more |
| `distance_m` | 1 to 1000000 | more |
| `calories` | 1 to 100000 | more |

- A finishing `time_sec` above the block's time cap gives `400 invalid_score`. A capped result needs a time type and a block with a time cap.
- `rank_value` is computed on write and is never shown.
- The place is `RANK()` over the athletes with a visible result. Equal results share a place (1, 2, 2, 4); the earlier first submission is listed first.

## Writing a result

`PUT` on the result route sends the score, a note of at most 1000 characters, and `program_version_id`, the version the screen showed.

- If that id is not the caller's current assigned version, the answer is `409 program_changed` and nothing is written.
- The participant is checked before the transaction and again after it takes the user row (key share) and the leaderboard row. A type change, switch-off, reassignment or version purge that committed first is seen. Someone who is no longer a participant gets `404 leaderboard_not_found`, and nothing is written. One still a participant on a moved version gets `409 program_changed`.
- The write commits before the answer is built. A caller who stops taking part after the commit gets `404 leaderboard_not_found`, and the stored result stays.
- The answer is the ranking after the write, plus `previous_rank` (`null` for a first result and for a hidden one). Athletes it moved down get a notice in the same transaction ([leaderboard-notifications.md](leaderboard-notifications.md)).
- The same values and note sent again write nothing (same `modified_at`). The comparison ignores the version, so after a sync an unchanged result keeps its old `program_version_id` until a value or the note changes.
- `DELETE` on the same route removes the caller's own result at any time: after a switch-off, after leaving the program, or when the block is hidden. It takes no leaderboard lock and answers `204` even for an unknown leaderboard. A type change running at the same time still counts the row until this commits.

## Fires

An athlete with a result of their own can put a fire on another athlete's result. `PUT` and `DELETE /client/leaderboard-results/{result_id}/reaction` take no body and answer `{reactions_count, reacted_by_me}`. Both are idempotent.

- Checks, in order: the result exists, its leaderboard is on, and both athletes take part (`404 leaderboard_not_found`); the result is not the caller's (`422 cannot_react_own_result`); the result is not hidden (`404 leaderboard_not_found`); the caller has a result on this leaderboard (`403 leaderboard_locked`).
- One fire per athlete and result. A changed result keeps its fires; deleting the result removes them.
- A taken-back fire counts nowhere. `PUT` on the same route puts it back. Its effect on the messages is in [leaderboard-notifications.md](leaderboard-notifications.md#timing).
- Counts include fires from athletes who have left the program since. The `entries` of an open ranking carry `reactions_count` and `reacted_by_me`; trainer entries carry `reactions_count`; the list item carries `my_reactions_count`.

## Trainer reads

Only the program's creator reads these, through `/trainer/programs/{program_id}/leaderboards`. Anyone else gets `404`. The list includes switched off leaderboards that have a result, with `enabled: false`. A switched off leaderboard with no result is left out. Switching it on again brings it back. `GET .../leaderboards/{leaderboard_id}` still answers for one the list leaves out.

- Week, day and block type come from the working tree, else the newest saved version with the block; `null` when neither has it.
- The full ranking holds every result. A hidden result carries `hidden` (`hidden_at`, `reason`), `edited_after_hidden`, its open `reports` and no rank. Former participants have `rank: null` and `is_participant: false`, and show the version number they entered on.
- Counts: `participants_count` counts every participant. `submitted_count` leaves out hidden results. `hidden_count` counts the current participants whose result is hidden. `open_reports_count` counts the open reports on all results of the leaderboard, former participants included.
- `not_submitted` lists the participants without a result. `outdated_count` counts active assignees whose version lacks the block, not counting clients the block is hidden from.

## Block operations

| Operation | Leaderboard on | Leaderboard off or absent |
| --- | --- | --- |
| Merge, ungroup | `409 block_has_leaderboard`, nothing changes | allowed; a row left without its block is cleaned up later |
| Copy block | the copy gets the title and type, no results | not copied |
| Duplicate exercise of a single | the new single gets the title and type, no results | not copied |
| Duplicate exercise of a group | same block, leaderboard stays | same block |
| Extract exercise from a group | the new single has none | none |
| Move block to another day | same row, leaderboard stays | none |
| Delete block in the working tree | the row stays; athletes on a version with the block still see it | the row stays |
| Delete or move the only exercise of a single | the block is removed, as with a block delete | the row stays |

A block that is out of the working tree cannot be switched off through the block route, so the trainer cannot switch it off until the orphan cleanup does. Athletes keep the block while their version holds it.

## Versions and sync

- A publish or discard changes no leaderboard row. A block that no published version holds is not seen by athletes.
- A sync moves the athlete to the latest version. If the new version lacks the block, the athlete stops being a participant and the result stays in the table.
- A purged version sets `program_version_id` to `NULL` on the results entered on it.

## Reassignment and deletion

- Reassigning or clearing an athlete ends their participation at once. Their results stay, shown to the trainer only. Deleting the athlete's account removes them ([account-deletion.md](account-deletion.md)).
- Deleting a trainer's account is refused (`409 account_deletion_unavailable`) while a leaderboard the account created or last edited sits in a program the account does not purge. A soft-deleted program the account created is purged with its leaderboards and results.

## Lock order

The leaderboard row is locked before any result row.

- A result write takes the user row (key share), then the leaderboard row (`FOR NO KEY UPDATE`). Athletes of one leaderboard write one at a time. Its overtaken notices lock the other athletes' user rows with key share and skip the locked ones.
- A reaction takes the caller's and the owner's user rows (key share, by id), then the result row (`FOR NO KEY UPDATE`). It never takes the leaderboard row.
- A trainer's settings take the program row, then the leaderboard row (`FOR UPDATE`). A new leaderboard's notices lock the participants' user rows the same way, skipping locked ones.
- A hide, an unhide or an admin's `hide_result` takes the user rows, then the leaderboard row, then the result row. A report takes the user rows, then the result row. Resolving a report takes the user rows, the result row, then the report. The moderation order is in [leaderboard-moderation.md](leaderboard-moderation.md#lock-order).
- Account deletion and the version purge take trainer, user or program rows first; leaderboard and result rows follow through foreign keys.

Result writes do not lock the assignment or the trainer row; the conditional write does the version check.

## Orphans and cleanup

An orphan's `block_key` is in no working tree and no saved version. Block visibility rules use the same rule ([garbage-cleanup.md](garbage-cleanup.md)).

- An orphan without results is deleted. An orphan with results is switched off and keeps them.
- The version cleanup runs this for one program after assign, reassign, clear, sync and program delete. It is best effort; later passes take what a failure leaves.
- `cleanup.Run`, used by `cmd/janitor`, runs it for every program. The janitor is not scheduled (no cron in `render.yaml` or `.github/workflows/`); it runs by hand.

## Reads outside the Arena

- The client program's block carries `leaderboard: {leaderboard_id, title, score_type}` when the caller takes part; otherwise `null`.
- `has_leaderboard_next` is `true` when the next day has such a block ([client-app.md](client-app.md)).
- `leaderboard_results` in a completion lists the caller's results for that day, from the current assignment only. A mark from an earlier program has `[]`.
- `FLAG_ARENA_ENABLED` only sets `arena_enabled` in `GET /app/config` ([app-config.md](app-config.md)); the API ignores it.
