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

-- name: MoveUserAvatar :exec
-- Telegram link merge: the app's photo goes to the surviving account. When both have one, the
-- one modified later stays whole, the surviving account's on equal times. FOR UPDATE waits for
-- an upload that is being written and moves its result; a later one waits for the merge. A later
-- delete by the app account also waits, then finds nothing and answers success, while the moved
-- copy stays. The source row goes with its user.
INSERT INTO mentorix.user_avatars (user_id, content_type, image, width, height, etag, created_at, modified_at)
SELECT sqlc.arg('to_user_id')::uuid, f.content_type, f.image, f.width, f.height, f.etag, f.created_at, f.modified_at
FROM mentorix.user_avatars f
WHERE f.user_id = sqlc.arg('from_user_id')::uuid
FOR UPDATE
ON CONFLICT (user_id) DO UPDATE
SET content_type = EXCLUDED.content_type,
    image = EXCLUDED.image,
    width = EXCLUDED.width,
    height = EXCLUDED.height,
    etag = EXCLUDED.etag,
    created_at = EXCLUDED.created_at,
    modified_at = EXCLUDED.modified_at
WHERE EXCLUDED.modified_at > user_avatars.modified_at;
