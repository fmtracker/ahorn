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
    cursor_id = 0,
    index_failures = 0,
    retry_at = 0;

-- name: DeleteLink :exec
DELETE FROM links WHERE discord_user_id = $1;

-- name: DeleteLinkWithToken :execrows
-- Removes a link only if it still holds the given token, so a revoked token
-- never deletes a link the user made again in the meantime.
DELETE FROM links WHERE discord_user_id = $1 AND access_token = $2;

-- Index upkeep.

-- name: LinksDueFull :many
-- Links never indexed or last rebuilt before the given time, oldest first, skipping those backing
-- off after failures.
SELECT * FROM links WHERE indexed_at < sqlc.arg(before) AND retry_at <= sqlc.arg(now)
ORDER BY indexed_at, discord_user_id LIMIT sqlc.arg(lim);

-- name: LinksDueUpdate :many
SELECT * FROM links WHERE indexed_at > 0 AND updated_at < sqlc.arg(before) AND retry_at <= sqlc.arg(now)
ORDER BY updated_at, discord_user_id LIMIT sqlc.arg(lim);

-- name: IndexFailed :exec
-- Counts a failed index job and keeps the link out of the queue until retry_at.
UPDATE links SET index_failures = index_failures + 1, retry_at = sqlc.arg(retry_at)
WHERE discord_user_id = sqlc.arg(discord_user_id) AND access_token = sqlc.arg(access_token);

-- name: SetIndexed :execrows
UPDATE links SET indexed_at = sqlc.arg(indexed_at), updated_at = sqlc.arg(indexed_at),
    cursor_at = sqlc.arg(cursor_at), cursor_id = sqlc.arg(cursor_id), is_private = sqlc.arg(is_private),
    play_total = sqlc.arg(play_total), index_failures = 0, retry_at = 0
WHERE discord_user_id = sqlc.arg(discord_user_id) AND access_token = sqlc.arg(access_token);

-- name: AdvanceCursor :execrows
-- Compare and swap, so two processes updating one user cannot both count the same plays, and an
-- update for a link that was replaced meanwhile counts nothing.
UPDATE links SET cursor_at = sqlc.arg(new_at), cursor_id = sqlc.arg(new_id), updated_at = sqlc.arg(updated_at),
    play_total = play_total + sqlc.arg(added), index_failures = 0, retry_at = 0
WHERE discord_user_id = sqlc.arg(discord_user_id) AND access_token = sqlc.arg(access_token)
  AND cursor_at = sqlc.arg(old_at) AND cursor_id = sqlc.arg(old_id);

-- name: TouchUpdated :exec
UPDATE links SET updated_at = $2, index_failures = 0, retry_at = 0 WHERE discord_user_id = $1;

-- name: SetPrivate :exec
-- femme's privacy setting, checked on every update so a profile made private leaves other
-- people's lists right away rather than at the next rebuild.
UPDATE links SET is_private = sqlc.arg(is_private)
WHERE discord_user_id = sqlc.arg(discord_user_id) AND access_token = sqlc.arg(access_token) AND is_private <> sqlc.arg(is_private);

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

-- Operations: /bot-stats and the /dev panel.

-- name: LinkStats :one
-- Links by index state. due_full counts indexed links whose daily rebuild is due.
SELECT count(*) AS links,
    count(*) FILTER (WHERE indexed_at = 0) AS never_indexed,
    count(*) FILTER (WHERE indexed_at > 0 AND indexed_at < sqlc.arg(full_before)) AS due_full,
    count(*) FILTER (WHERE indexed_at > 0 AND updated_at < sqlc.arg(update_before)) AS due_update,
    count(*) FILTER (WHERE is_private) AS private,
    count(*) FILTER (WHERE retry_at > sqlc.arg(now)) AS backing_off,
    -- 1 is a queued rebuild, not a time.
    coalesce(min(indexed_at) FILTER (WHERE indexed_at > 1), 0)::bigint AS oldest_index,
    coalesce(sum(play_total), 0)::bigint AS plays
FROM links;

-- name: ListLinks :many
SELECT * FROM links ORDER BY created_at DESC, discord_user_id LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: FindLinksByUsername :many
SELECT * FROM links WHERE lower(fm_username) = lower(sqlc.arg(username)::text) ORDER BY created_at DESC LIMIT 25;

-- name: UserGuilds :many
SELECT guild_id, display_name, seen_at FROM guild_users WHERE discord_user_id = sqlc.arg(discord_user_id)
ORDER BY seen_at DESC, guild_id LIMIT sqlc.arg(lim);

-- name: CountUserGuilds :one
SELECT count(*) FROM guild_users WHERE discord_user_id = $1;

-- name: QueueRebuild :execrows
-- Makes an indexed link due for a full rebuild while it stays usable; see 0003_rebuild_uncapped.sql.
-- A queued link is tried at once, even while backing off.
UPDATE links SET indexed_at = 1, retry_at = 0 WHERE discord_user_id = $1 AND indexed_at > 0;

-- name: QueueRebuildAll :execrows
UPDATE links SET indexed_at = 1, retry_at = 0 WHERE indexed_at > 0;

-- name: ResetLinkIndex :exec
-- Before DeletePlays, in the same transaction: index writers lock the link row before plays.
-- The link then counts as never indexed, so the next command waits for a first index.
UPDATE links SET indexed_at = 0, updated_at = 0, cursor_at = 0, cursor_id = 0, play_total = 0,
    index_failures = 0, retry_at = 0
WHERE discord_user_id = $1;

-- name: ForgetUserGuilds :execrows
DELETE FROM guild_users WHERE discord_user_id = $1;

-- name: GuildStats :one
SELECT count(DISTINCT guild_id) AS guilds, count(*) AS memberships FROM guild_users;

-- name: TopGuilds :many
SELECT guild_id, count(*) AS members, max(seen_at)::bigint AS last_seen FROM guild_users
GROUP BY guild_id ORDER BY members DESC, guild_id LIMIT sqlc.arg(lim);

-- name: ForgetGuild :execrows
DELETE FROM guild_users WHERE guild_id = $1;

-- name: PruneItems :execrows
-- Names nobody's index counts anymore. Only through Store.PruneUnusedItems, which locks out index
-- writes while it runs.
DELETE FROM items i WHERE NOT EXISTS (SELECT 1 FROM plays p WHERE p.kind = i.kind AND p.item_id = i.id);

-- name: PruneGuildUsers :execrows
-- Sightings of people with no link; they are recorded again when they next use ahorn there.
DELETE FROM guild_users g WHERE NOT EXISTS (SELECT 1 FROM links l WHERE l.discord_user_id = g.discord_user_id);

-- Server charts, from the index of a server's members. Private profiles never count.

-- name: GuildMembers :one
-- How many members of a server ahorn knows the plays of.
SELECT count(*) FROM guild_users g
JOIN links l ON l.discord_user_id = g.discord_user_id AND NOT l.is_private AND l.indexed_at > 0
WHERE g.guild_id = $1;

-- name: GuildTop :many
-- The most played artists, albums or tracks among a server's members.
SELECT i.id, i.name, i.artist, sum(p.plays)::bigint AS plays, count(*) AS listeners
FROM guild_users g
JOIN links l ON l.discord_user_id = g.discord_user_id AND NOT l.is_private
JOIN plays p ON p.discord_user_id = g.discord_user_id AND p.kind = sqlc.arg(kind)
JOIN items i ON i.kind = p.kind AND i.id = p.item_id
WHERE g.guild_id = sqlc.arg(guild_id)
GROUP BY i.id, i.name, i.artist
ORDER BY plays DESC, i.id
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: GuildCrowns :many
-- Each artist's two members with the most plays, among those with at least min_plays: the crown
-- holder (place 1) and who comes next. Ties go to the lower Discord ID.
SELECT item_id, name, discord_user_id, display_name, fm_username, plays, place FROM (
    SELECT p.item_id, i.name, p.discord_user_id, g.display_name, l.fm_username, p.plays,
        row_number() OVER (PARTITION BY p.item_id ORDER BY p.plays DESC, p.discord_user_id) AS place
    FROM guild_users g
    JOIN links l ON l.discord_user_id = g.discord_user_id AND NOT l.is_private
    JOIN plays p ON p.discord_user_id = g.discord_user_id AND p.kind = 0 AND p.plays >= sqlc.arg(min_plays)
    JOIN items i ON i.kind = 0 AND i.id = p.item_id
    WHERE g.guild_id = sqlc.arg(guild_id)
) ranked
WHERE place <= 2
ORDER BY item_id, place;

-- Items femme joined into others: an artist under several names becomes one (its old id answers
-- with the new one), and an album or track of the same title under both goes. Callers run these
-- in one transaction, in this order: links, items, plays, the order index writers lock them in.

-- name: QueueRebuildForItem :execrows
-- Every link counting the item becomes due for a full rebuild, locked in ID order.
UPDATE links SET indexed_at = 1, retry_at = 0
WHERE discord_user_id IN (
    SELECT l.discord_user_id FROM links l
    JOIN plays p ON p.discord_user_id = l.discord_user_id AND p.kind = sqlc.arg(kind) AND p.item_id = sqlc.arg(item_id)
    WHERE l.indexed_at > 1
    ORDER BY l.discord_user_id
    FOR UPDATE OF l);

-- name: LockItems :many
SELECT id FROM items WHERE kind = sqlc.arg(kind) AND id = ANY(sqlc.arg(ids)::bigint[]) ORDER BY id FOR UPDATE;

-- name: MovePlays :exec
-- Adds each user's count of one item to their count of another.
INSERT INTO plays (discord_user_id, kind, item_id, plays)
SELECT p.discord_user_id, p.kind, sqlc.arg(into_id)::bigint, p.plays FROM plays p WHERE p.kind = sqlc.arg(kind) AND p.item_id = sqlc.arg(item_id)
ON CONFLICT (discord_user_id, kind, item_id) DO UPDATE SET plays = plays.plays + excluded.plays;

-- name: DeleteItemPlays :exec
DELETE FROM plays WHERE kind = $1 AND item_id = $2;

-- name: DeleteItem :exec
DELETE FROM items WHERE kind = $1 AND id = $2;

-- Settings of the bot itself.

-- name: GetSetting :one
SELECT value FROM bot_settings WHERE key = $1;

-- name: PutSetting :exec
INSERT INTO bot_settings (key, value, updated_at) VALUES ($1, $2, $3)
ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;
