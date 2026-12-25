-- Times are Unix seconds, as femme gives them.

-- Trigram indexes make substring search on names fast. pg_trgm is a trusted extension, so the
-- database owner may create it.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE links (
    discord_user_id text PRIMARY KEY,
    fm_username text NOT NULL,
    access_token text NOT NULL,
    scope text NOT NULL,
    created_at bigint NOT NULL,
    is_private boolean NOT NULL DEFAULT false,
    -- Last full rebuild and last incremental update of the play index; 0 = never.
    indexed_at bigint NOT NULL DEFAULT 0,
    updated_at bigint NOT NULL DEFAULT 0,
    -- The newest play counted, in femme's history order (listened_at, id).
    cursor_at bigint NOT NULL DEFAULT 0,
    cursor_id bigint NOT NULL DEFAULT 0
);
CREATE INDEX links_due_full ON links (indexed_at);
CREATE INDEX links_due_update ON links (updated_at) WHERE indexed_at > 0;

-- The play index behind Who Knows. items names what it has seen, by kind (0 artist, 1 album,
-- 2 track) and femme ID; artist is empty for artists. name_key and artist_key are the names
-- lower-cased by ahorn, so search does not depend on the database's locale.
CREATE TABLE items (
    kind smallint NOT NULL,
    id bigint NOT NULL,
    name text NOT NULL,
    artist text NOT NULL,
    name_key text NOT NULL,
    artist_key text NOT NULL,
    PRIMARY KEY (kind, id)
);
CREATE INDEX items_name ON items (kind, name_key);
CREATE INDEX items_artist ON items (kind, artist_key);
CREATE INDEX items_name_trgm ON items USING gin (name_key gin_trgm_ops);
CREATE INDEX items_artist_trgm ON items USING gin (artist_key gin_trgm_ops);

CREATE TABLE plays (
    discord_user_id text NOT NULL REFERENCES links (discord_user_id) ON DELETE CASCADE,
    kind smallint NOT NULL,
    item_id bigint NOT NULL,
    plays bigint NOT NULL,
    PRIMARY KEY (discord_user_id, kind, item_id)
);
CREATE INDEX plays_rank ON plays (kind, item_id, plays DESC);

-- Who has been seen in which Discord server, from their interactions there. ahorn runs without
-- the privileged members intent, so this is how "in this server" is known.
CREATE TABLE guild_users (
    guild_id text NOT NULL,
    discord_user_id text NOT NULL,
    display_name text NOT NULL,
    seen_at bigint NOT NULL,
    PRIMARY KEY (guild_id, discord_user_id)
);
