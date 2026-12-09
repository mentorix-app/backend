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
