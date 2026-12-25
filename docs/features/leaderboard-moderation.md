# Leaderboard moderation

**Status:** implemented (hiding, reports, trainer resolve, admin queue)  
**Code:** `internal/leaderboard/moderation.go` (hide and unhide, shared locks), `internal/leaderboard/report.go` (reports, resolve, admin queue), `internal/leaderboard/handlers.go` and `internal/admin/handlers.go` (routes), `internal/notification/leaderboard.go` (report message), `db/migrations/000044_leaderboard_moderation.up.sql`

## Purpose

A trainer takes a result off the ranking of one leaderboard, with a reason, and can put it back. An athlete reports another athlete's result. The program's trainer closes the reports on their own programs. An admin works through the open reports of all programs.

## Tables

Defined in [db/schema.sql](../../db/schema.sql):

- `program_block_leaderboard_hidden_clients`: one row per athlete and leaderboard that is hidden. It holds `hidden_at`, `hidden_by`, `reason` and `edited_after_hidden`. The hide is kept per athlete and leaderboard, so deleting the result and entering it again keeps the hide.
- `program_block_leaderboard_result_reports`: one row per report. A report is open while `resolved_at` is `NULL`. `resolved_by` names the account that closed it. A partial unique index allows one open report per reporter and result.

## Hiding

- The program's trainer hides a result with a reason of 1 to 200 characters: `POST /trainer/leaderboard-results/{result_id}/hide`. Hiding again replaces the reason and the time, and clears `edited_after_hidden`.
- `POST /trainer/leaderboard-results/{result_id}/unhide` removes the hide. On a result that is not hidden it changes nothing.
- A hide works on a switched off leaderboard, on an archived program and on the result of a former participant. A soft-deleted program answers `404`.
- Hiding closes every open report on the result, with the trainer as `resolved_by`.
- The program's trainer can lift any hide on their program, an admin's included. The hide, unhide and resolve log lines are the trace.
- A changed result of a hidden athlete keeps its hide and sets `edited_after_hidden`. A write that changes nothing leaves the flag as it is.
- The athlete's view is in [leaderboards.md](leaderboards.md#what-the-athlete-sees). Messages are in [leaderboard-notifications.md](leaderboard-notifications.md#hidden-results).

## Reports

An athlete reports a result with `POST /client/leaderboard-results/{result_id}/reports`.

- Reasons: `inappropriate_name`, `inappropriate_avatar`, `fake_result`, `other`. The comment is optional and at most 500 characters. Control characters other than line breaks and tabs are refused.
- The checks are those of a fire ([leaderboards.md](leaderboards.md#fires)). An athlete who reports their own result gets `422 cannot_report_own_result`. A hidden result answers `404` to the reporter.
- One open report per reporter and result. A repeat answers `200` with the open report. Once that report is closed, the same athlete can report again and gets `201`.
- The author of a result sees no reports and no reporter names.

The trainer sees the reports on a result:

- Ranking entries carry the open reports on the result, oldest first, each with `report_id`, `reason`, `comment`, `created_at` and `reporter`. The leaderboard list carries `open_reports_count`.
- `POST /trainer/leaderboard-reports/{report_id}/resolve` closes one report and takes no body. A report on another trainer's program answers `404`. A report that is already closed answers `204` and changes nothing.

The first open report on a result also asks for a Telegram message to the trainer. The trainer gets at most one per leaderboard and reported athlete in 24 hours ([leaderboard-notifications.md](leaderboard-notifications.md#reports)).

## Admin queue

- `GET /admin/leaderboard-reports` lists the open reports of programs that are not soft-deleted, oldest first. `page` and `limit` work as in other lists. `status` takes `open` only; any other value answers `400`.
- Each item holds the report, the reporter, the result (score, note and hidden state), the athlete, the leaderboard, the program and the trainer. The shape is in [api/openapi.yaml](../../api/openapi.yaml).
- `POST /admin/leaderboard-reports/{report_id}/resolve` takes `action` and an optional `reason`:
  - `dismiss` closes the report.
  - `hide_result` hides the result and closes its open reports, with the admin as `hidden_by`. `reason` is checked as a hide reason. Without a reason, an existing hide stays as it is.
  - `remove_avatar` deletes the athlete's uploaded photo and closes the report.
- On a closed report, `dismiss` answers `204` and changes nothing. `hide_result` and `remove_avatar` answer `409 report_already_resolved` and change nothing.
- A report that does not exist, or whose program is soft-deleted, answers `404 leaderboard_not_found`. Each resolution writes one info log line with the ids.

## Log

A trainer's hide, unhide and resolve each write one info line after the commit. It holds the trainer, result, athlete and leaderboard ids, and the report id for a resolve. It never holds a reason, comment, title or name. An unhide of a result that is not hidden writes no line, and neither does a resolve of a closed report.

## Limits

- A report goes with the result when the result's author deletes the result.
- A report closed by the trainer leaves the admin queue.
- A trainer without Telegram sees reports only in the API answers.
- Removing an uploaded photo leaves the Telegram photo, which shows again.
- `hidden_count` counts current participants only.

## Lock order

Each write checks its target without a lock, takes its locks, and checks again under them. A stranger's target locks nothing.

- Hide, unhide and the admin's `hide_result`: the actor's and the athlete's user rows (key share, in id order), the leaderboard (`FOR NO KEY UPDATE`), the result (`FOR NO KEY UPDATE`), then the hide row and the reports.
- Report: the reporter's and the trainer's user rows (key share, in id order), the result (`FOR NO KEY UPDATE`), then the new report and its notice.
- Trainer resolve, and the admin's `dismiss` and `remove_avatar`: the two user rows, the result, then the report.

A result write takes the leaderboard row before its result row. A hide takes the same leaderboard lock, so the two cannot interleave. The general order is in [leaderboards.md](leaderboards.md#lock-order).
