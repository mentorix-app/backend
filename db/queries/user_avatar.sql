-- name: GetUserAvatarEtag :one
SELECT etag
FROM mentorix.user_avatars
WHERE user_id = $1;

-- name: GetUserAvatar :one
SELECT image, etag
FROM mentorix.user_avatars
WHERE user_id = $1;

-- name: UpsertUserAvatar :exec
INSERT INTO mentorix.user_avatars (user_id, content_type, image, width, height, etag)
VALUES ($1, 'image/jpeg', $2, $3, $4, $5)
ON CONFLICT (user_id) DO UPDATE
SET content_type = EXCLUDED.content_type,
    image = EXCLUDED.image,
    width = EXCLUDED.width,
    height = EXCLUDED.height,
    etag = EXCLUDED.etag,
    modified_at = now();

-- name: DeleteUserAvatar :exec
DELETE FROM mentorix.user_avatars
WHERE user_id = $1;
