-- name: GetLink :one
SELECT * FROM links WHERE discord_user_id = ?;

-- name: UpsertLink :exec
INSERT INTO links (discord_user_id, fm_username, session_token, created_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(discord_user_id) DO UPDATE SET
    fm_username = excluded.fm_username,
    session_token = excluded.session_token,
    created_at = excluded.created_at;

-- name: DeleteLink :exec
DELETE FROM links WHERE discord_user_id = ?;
