# Admin

**Status:** implemented  
**Code:** `internal/admin/`

## Purpose

The `admin` role is separate from `trainer` and `client`. Admins manage the global exercise catalog and trainer plans, may remove a user's uploaded profile photo, and work through the queue of open Arena reports; everything else is view-only.

## Permissions

- Exercises: CRUD **global** exercises; can view but not edit trainer private exercises.
- Programs, clients: view only (lists and details); mutations return `403`.
- Plans: grant and revoke permanent plan grants to trainers.
- Arena reports: list the open reports and dismiss one, hide its result or remove the athlete's photo; see [leaderboard-moderation.md](leaderboard-moderation.md).

## Database

`user_roles` table with trigger `user_roles_admin_exclusive_trg` (migration `000024`): the `admin` role is incompatible with `trainer` or `client`.

## API

Contract: `api/openapi.yaml`.

- `PUT /admin/trainers/{user_id}/plan`, `DELETE /admin/trainers/{user_id}/plan` — grant or revoke a plan; see [subscriptions.md](subscriptions.md).
- `GET /admin/leaderboard-reports` and `POST /admin/leaderboard-reports/{report_id}/resolve` are the report queue; see [leaderboard-moderation.md](leaderboard-moderation.md).
- `DELETE /admin/users/{user_id}/avatar` removes the user's uploaded profile photo (`204`, also when there is none); see [user-avatar.md](user-avatar.md).
- No endpoint exists to grant the `admin` role (role is set only via database or migration).

## See also

- [auth.md](auth.md)
- [subscriptions.md](subscriptions.md)
