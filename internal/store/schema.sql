CREATE TABLE IF NOT EXISTS links (
    discord_user_id TEXT PRIMARY KEY,
    fm_username TEXT NOT NULL,
    session_token TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
