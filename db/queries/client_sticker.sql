-- Day stickers: a user's own short notes pinned to calendar days.

-- name: ListClientDayStickers :many
SELECT user_id, sticker_date, icon, color, text, created_at, modified_at
FROM mentorix.client_day_stickers
WHERE user_id = $1
  AND sticker_date BETWEEN sqlc.arg(from_date)::date AND sqlc.arg(to_date)::date
ORDER BY sticker_date ASC;

-- name: UpsertClientDaySticker :one
INSERT INTO mentorix.client_day_stickers (user_id, sticker_date, icon, color, text)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, sticker_date) DO UPDATE
SET icon = EXCLUDED.icon,
    color = EXCLUDED.color,
    text = EXCLUDED.text,
    modified_at = now()
RETURNING user_id, sticker_date, icon, color, text, created_at, modified_at;

-- name: DeleteClientDaySticker :exec
DELETE FROM mentorix.client_day_stickers
WHERE user_id = $1 AND sticker_date = $2;

-- name: MoveClientDayStickers :exec
-- Telegram link merge: the app's stickers go to the surviving account. On a date both have, the
-- one modified later stays whole, the surviving account's on equal times. FOR UPDATE waits for
-- an edit of an app sticker that is being written and moves its result; a later save waits for
-- the merge. A later delete by the app account also waits, then finds nothing and answers
-- success, while the moved copy stays. The source rows go with their user.
INSERT INTO mentorix.client_day_stickers (user_id, sticker_date, icon, color, text, created_at, modified_at)
SELECT sqlc.arg('to_user_id')::uuid, f.sticker_date, f.icon, f.color, f.text, f.created_at, f.modified_at
FROM mentorix.client_day_stickers f
WHERE f.user_id = sqlc.arg('from_user_id')::uuid
ORDER BY f.sticker_date
FOR UPDATE
ON CONFLICT (user_id, sticker_date) DO UPDATE
SET icon = EXCLUDED.icon,
    color = EXCLUDED.color,
    text = EXCLUDED.text,
    created_at = EXCLUDED.created_at,
    modified_at = EXCLUDED.modified_at
WHERE EXCLUDED.modified_at > client_day_stickers.modified_at;
