-- name: GetLink :one
SELECT * FROM links WHERE discord_user_id = $1;

-- name: UpsertLink :exec
-- A new link starts with an empty index.
INSERT INTO links (discord_user_id, fm_username, access_token, scope, created_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (discord_user_id) DO UPDATE SET
    fm_username = excluded.fm_username,
    access_token = excluded.access_token,
    scope = excluded.scope,
    created_at = excluded.created_at,
    indexed_at = 0,
    updated_at = 0,
    cursor_at = 0,
    cursor_id = 0;

-- name: DeleteLink :exec
DELETE FROM links WHERE discord_user_id = $1;

-- name: DeleteLinkWithToken :exec
-- Removes a link only if it still holds the given token, so a revoked token
-- never deletes a link the user made again in the meantime.
DELETE FROM links WHERE discord_user_id = $1 AND access_token = $2;

-- Index upkeep.

-- name: LinksDueFull :many
-- Links never indexed or last rebuilt before the given time, oldest first.
SELECT * FROM links WHERE indexed_at < sqlc.arg(before) ORDER BY indexed_at LIMIT sqlc.arg(lim);

-- name: LinksDueUpdate :many
SELECT * FROM links WHERE indexed_at > 0 AND updated_at < sqlc.arg(before) ORDER BY updated_at LIMIT sqlc.arg(lim);

-- name: SetIndexed :execrows
UPDATE links SET indexed_at = sqlc.arg(indexed_at), updated_at = sqlc.arg(indexed_at),
    cursor_at = sqlc.arg(cursor_at), cursor_id = sqlc.arg(cursor_id), is_private = sqlc.arg(is_private),
    play_total = sqlc.arg(play_total)
WHERE discord_user_id = sqlc.arg(discord_user_id) AND access_token = sqlc.arg(access_token);

-- name: AdvanceCursor :execrows
-- Compare and swap, so two processes updating one user cannot both count the same plays, and an
-- update for a link that was replaced meanwhile counts nothing.
UPDATE links SET cursor_at = sqlc.arg(new_at), cursor_id = sqlc.arg(new_id), updated_at = sqlc.arg(updated_at),
    play_total = play_total + sqlc.arg(added)
WHERE discord_user_id = sqlc.arg(discord_user_id) AND access_token = sqlc.arg(access_token)
  AND cursor_at = sqlc.arg(old_at) AND cursor_id = sqlc.arg(old_id);

-- name: TouchUpdated :exec
UPDATE links SET updated_at = $2 WHERE discord_user_id = $1;

-- name: DeletePlays :exec
DELETE FROM plays WHERE discord_user_id = $1;

-- name: CopyPlays :copyfrom
-- A full rebuild's counts, after DeletePlays.
INSERT INTO plays (discord_user_id, kind, item_id, plays) VALUES ($1, $2, $3, $4);

-- name: SetPlays :exec
INSERT INTO plays (discord_user_id, kind, item_id, plays) VALUES ($1, $2, $3, $4)
ON CONFLICT (discord_user_id, kind, item_id) DO UPDATE SET plays = excluded.plays;

-- name: AddPlays :exec
-- Adds counts to one user's rows. Callers sort the rows and give each once. The unnest calls zip
-- the arrays row by row.
INSERT INTO plays (discord_user_id, kind, item_id, plays)
SELECT sqlc.arg(discord_user_id)::text, unnest(sqlc.arg(kinds)::smallint[]), unnest(sqlc.arg(item_ids)::bigint[]), unnest(sqlc.arg(counts)::bigint[])
ON CONFLICT (discord_user_id, kind, item_id) DO UPDATE SET plays = plays.plays + excluded.plays;

-- name: UpsertItems :exec
-- Names items in bulk. Callers sort the rows by (kind, id) and give each once: a consistent lock
-- order keeps concurrent index writes from deadlocking.
INSERT INTO items (kind, id, name, artist, name_key, artist_key)
SELECT unnest(sqlc.arg(kinds)::smallint[]), unnest(sqlc.arg(ids)::bigint[]), unnest(sqlc.arg(names)::text[]), unnest(sqlc.arg(artists)::text[]),
    unnest(sqlc.arg(name_keys)::text[]), unnest(sqlc.arg(artist_keys)::text[])
ON CONFLICT (kind, id) DO UPDATE SET name = excluded.name, artist = excluded.artist, name_key = excluded.name_key, artist_key = excluded.artist_key
WHERE (items.name, items.artist) IS DISTINCT FROM (excluded.name, excluded.artist);

-- name: GetItem :one
SELECT * FROM items WHERE kind = $1 AND id = $2;

-- Who Knows. Private femme profiles only ever show to their owner.

-- name: WhoKnowsGuild :many
SELECT p.discord_user_id, l.fm_username, g.display_name, g.seen_at, p.plays
FROM plays p
JOIN links l ON l.discord_user_id = p.discord_user_id
JOIN guild_users g ON g.discord_user_id = p.discord_user_id AND g.guild_id = sqlc.arg(guild_id)
WHERE p.kind = sqlc.arg(kind) AND p.item_id = sqlc.arg(item_id)
  AND (NOT l.is_private OR l.discord_user_id = sqlc.arg(viewer))
ORDER BY p.plays DESC, p.discord_user_id
LIMIT sqlc.arg(lim);

-- name: WhoKnowsGlobal :many
SELECT p.discord_user_id, l.fm_username, p.plays
FROM plays p
JOIN links l ON l.discord_user_id = p.discord_user_id
WHERE p.kind = sqlc.arg(kind) AND p.item_id = sqlc.arg(item_id)
  AND (NOT l.is_private OR l.discord_user_id = sqlc.arg(viewer))
ORDER BY p.plays DESC, p.discord_user_id
LIMIT sqlc.arg(lim);

-- name: ListenerStats :one
-- Listeners and plays of an item, in one server or, with an empty guild_id, everywhere.
SELECT count(*) AS listeners, coalesce(sum(p.plays), 0)::bigint AS plays
FROM plays p
JOIN links l ON l.discord_user_id = p.discord_user_id
WHERE p.kind = sqlc.arg(kind) AND p.item_id = sqlc.arg(item_id)
  AND (NOT l.is_private OR l.discord_user_id = sqlc.arg(viewer))
  AND (sqlc.arg(guild_id)::text = '' OR EXISTS (
    SELECT 1 FROM guild_users g WHERE g.guild_id = sqlc.arg(guild_id)::text AND g.discord_user_id = p.discord_user_id));

-- name: UserPlays :one
SELECT plays FROM plays WHERE discord_user_id = $1 AND kind = $2 AND item_id = $3;

-- name: CountAbove :one
-- How many listeners have more plays than given, for a rank.
SELECT count(*) FROM plays p
JOIN links l ON l.discord_user_id = p.discord_user_id
WHERE p.kind = sqlc.arg(kind) AND p.item_id = sqlc.arg(item_id) AND p.plays > sqlc.arg(plays)
  AND NOT l.is_private
  AND (sqlc.arg(guild_id)::text = '' OR EXISTS (
    SELECT 1 FROM guild_users g WHERE g.guild_id = sqlc.arg(guild_id)::text AND g.discord_user_id = p.discord_user_id));

-- Overviews.

-- name: UserTopByArtist :many
-- A user's most played albums or tracks of one artist.
SELECT i.id, i.name, p.plays FROM plays p
JOIN items i ON i.kind = p.kind AND i.id = p.item_id
WHERE p.discord_user_id = sqlc.arg(discord_user_id) AND p.kind = sqlc.arg(kind) AND i.artist_key = sqlc.arg(artist_key)
ORDER BY p.plays DESC, i.id LIMIT sqlc.arg(lim);

-- name: TopByArtist :many
-- The most played albums or tracks of one artist among everyone ahorn knows.
SELECT i.id, i.name, sum(p.plays)::bigint AS plays, count(*) AS listeners
FROM items i
JOIN plays p ON p.kind = i.kind AND p.item_id = i.id
JOIN links l ON l.discord_user_id = p.discord_user_id AND NOT l.is_private
WHERE i.kind = sqlc.arg(kind) AND i.artist_key = sqlc.arg(artist_key)
GROUP BY i.id, i.name ORDER BY plays DESC, i.id LIMIT sqlc.arg(lim);

-- Search, for autocomplete and typed names. Keys and patterns are lower-cased by ahorn.

-- name: SearchUserItems :many
SELECT i.kind, i.id, i.name, i.artist, p.plays FROM plays p
JOIN items i ON i.kind = p.kind AND i.id = p.item_id
WHERE p.discord_user_id = sqlc.arg(discord_user_id) AND p.kind = sqlc.arg(kind)
  AND (i.name_key LIKE sqlc.arg(pattern) OR i.artist_key LIKE sqlc.arg(pattern))
ORDER BY p.plays DESC, i.id LIMIT sqlc.arg(lim);

-- name: SearchItems :many
SELECT * FROM items
WHERE kind = sqlc.arg(kind) AND (name_key LIKE sqlc.arg(pattern) OR artist_key LIKE sqlc.arg(pattern))
ORDER BY length(name), name, id LIMIT sqlc.arg(lim);

-- name: FindItemByName :one
-- An exact name, preferring what the user played most. artist_key narrows albums and tracks.
SELECT i.* FROM items i
LEFT JOIN plays p ON p.kind = i.kind AND p.item_id = i.id AND p.discord_user_id = sqlc.arg(discord_user_id)
WHERE i.kind = sqlc.arg(kind) AND i.name_key = sqlc.arg(name_key)
  AND (sqlc.arg(artist_key)::text = '' OR i.artist_key = sqlc.arg(artist_key)::text)
ORDER BY coalesce(p.plays, 0) DESC, i.id LIMIT 1;

-- Server membership.

-- name: SeeGuildUser :exec
INSERT INTO guild_users (guild_id, discord_user_id, display_name, seen_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (guild_id, discord_user_id) DO UPDATE SET display_name = excluded.display_name, seen_at = excluded.seen_at;

-- name: DeleteGuildUser :exec
DELETE FROM guild_users WHERE guild_id = $1 AND discord_user_id = $2;

-- name: CountIndexed :many
-- How many artists, albums and tracks a user's index holds.
SELECT kind, count(*) AS items FROM plays WHERE discord_user_id = $1 GROUP BY kind ORDER BY kind;
