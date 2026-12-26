# ahorn

discord bot for fmtracker. talks to femme through [libgo](https://github.com/fmtracker/libgo).

## Setup

register ahorn as an app on femme once, with a signed-in session token. leave
`redirect_uris` empty: the bot signs users in with the device flow.

```sh
curl -X POST "$FEMME_API_URL/v1/me/apps" \
  -H "Authorization: Bearer $SESSION" -H 'Content-Type: application/json' \
  -d '{"name":"ahorn"}'
```

```sh
cp .env.example .env    # then set DISCORD_TOKEN and FEMME_CLIENT_ID
```

put the returned `client_id` in `.env` as `FEMME_CLIENT_ID`.

## Database

PostgreSQL 13 or newer. ahorn migrates it on start and needs the `pg_trgm` extension, which the
database owner may create. For development, `devenv up` starts PostgreSQL 17 on
`127.0.0.1:5433` with the databases `ahorn` and `ahorn_test` (femme's own keeps 5432):

```sh
devenv up -d          # or without -d, in its own terminal
go run .
```

If 5433 is taken, devenv quietly picks the next free port; `.env` still says 5433, so free
the port or update the URLs.

Tests use `AHORN_TEST_DATABASE_URL` and skip without it. Each test gets its own schema, so the
devenv `ahorn_test` database works, as does a throwaway cluster:

```sh
go test ./...                                  # with AHORN_TEST_DATABASE_URL from .env
scripts/with-postgres.sh go test ./...         # needs initdb on PATH
sqlc generate                                  # after editing internal/store/queries.sql
```

## Docker

`compose.yaml` runs ahorn with a PostgreSQL 17 of its own. Set `AHORN_DB_PASSWORD` in `.env`
(URL-safe, e.g. `openssl rand -hex 24`), then:

```sh
docker compose up -d --build
```

- Compose sets the database URL itself and overrides `.env`'s `127.0.0.1` addresses:
  `FEMME_API_URL` becomes `AHORN_DOCKER_FEMME_URL`, by default
  `http://host.docker.internal:5882`. femme must listen beyond `127.0.0.1` for that to reach it.
- The sign-in pages are published on `127.0.0.1:5883` of the host. Behind a reverse proxy, add
  `AHORN_WEB_TRUST_PROXY=1`, or every visitor looks like the proxy to femme's login limits.
- The `db` volume holds the users' FmTracker tokens in plain text: keep it private and back it up.

With a PostgreSQL elsewhere, the image runs on its own:

```sh
docker build -t ahorn .
docker run -d --restart unless-stopped --env-file .env \
  -e AHORN_DATABASE_URL=postgres://ahorn:PASSWORD@db.example:5432/ahorn \
  -e FEMME_API_URL=http://femme.example:5882 ahorn
```

## Sign-in pages

with `AHORN_WEB_LISTEN` set, ahorn serves the consent pages femme sends browsers to:
`/oauth/device` (device codes, what `/login` uses) and `/oauth/authorize` (code flow for
other apps). point femme at it:

```sh
FEMME_WEB_URL=http://127.0.0.1:5883   # no trailing slash
```

users sign in with their femme password on these pages, so serve them over https in
production (reverse proxy + `AHORN_WEB_TRUST_PROXY=1`). ahorn forwards the visitor's
address as `X-Forwarded-For`; run femme with `FEMME_TRUST_PROXY=1` so login limits count
per visitor instead of per ahorn. Last.fm desktop sign-in (`/connect/lastfm`) is not served.

## Commands

- `/fm [user] [canvas]` the current track, or the last one, with cover art and its play count;
  `canvas: true` shows it as an image card.
- `/recent [user]` plays in pages of 10.
- `/whoknows artist|album|track [name] [canvas]` who in the server plays it most, with your rank.
- `/globalwhoknows artist|album|track [name] [canvas]` the same over everyone linked to ahorn.
- `/artist`, `/album`, `/track [name]` an overview: genres, year, length, your plays and server
  rank, server and FmTracker listeners, the server's top 3, and for artists their top tracks
  and albums.
- `/profile [user]` totals, listening time, streaks, all-time favourites and shared taste with
  you, with a chart image: plays per week over 12 weeks and a heatmap of plays per day over 26
  weeks (in UTC; Discord does not tell bots a user's time zone), coloured after their top artist.
- `/top artists|albums|tracks|genres|countries|years [period] [user]` paged, with a period menu.
- `/chart [size] [period] [user]` a 3×3 to 5×5 grid of the most played album covers (the last
  7 days unless asked), with a period menu.
- `/taste user [period] [canvas]` your top artists next to theirs, the ones you share, femme's taste
  score and the genres you share or don't.
- `/server artists|albums|tracks [canvas]` what the server's members play the most, from the index, with
  a menu opening Who Knows for any entry.
- `/crowns [user] [canvas]` artists someone plays more than anyone else in the server (30 plays at
  least), who comes next, and the members with the most crowns.
- `/plays artist|album|track [name] [user]` a play count, its share of all plays and its ranks.
- `/pace [goal] [user]` when the next milestone (or `goal`) comes at the last 30 days' pace.
- `/year [year] [user]` a year in review: totals and the change on the year before, top
  artists, albums, tracks and genres, the busiest month and the best streak.
- `/recommend [kind]` femme's suggestions of artists or tracks you haven't played.
- `/neighbours [canvas]` the FmTracker users with the closest taste; those on ahorn can be compared
  with `/taste` from its menu. Their Discord accounts are never shown.
- `/login` links an account through femme's OAuth device flow (scope `read:private`).
- `/logout` revokes the token and unlinks.
- `/update` re-reads all your plays now, such as after correcting, importing or syncing history.
- `/bot-profile [nick] [avatar] [banner] [bio] [reset]` ahorn's nickname, avatar, banner and bio in
  the server, for members with Manage Server (Discord offers it to them only, and ahorn checks
  again); nothing given shows them, `reset` goes back to the global profile. Images are
  attachments, fetched from Discord's own servers only. Each change names who made it in the
  server's audit log.
- `/bot-stats` health of ahorn, Discord, femme, the database, the index and caches, privately.
  developers also see the host, database and femme addresses and error details.
- `/dev [user]` the control panel, only registered when `AHORN_DEV_IDS` lists Discord user IDs
  (`123,456`) and refused to anyone else. pages for users (inspect a link, rebuild, wipe or queue
  its index, forget its servers, unlink), the indexer (run, pause, rebuild everyone), caches,
  the database (analyze, prune), Discord (shards, installs, servers, re-sync commands), femme,
  the bot's presence (status, and an activity set in a form), the runtime (GC, log level, shut
  down) and pending sign-ins, plus a maintenance mode that turns
  everyone else away with a message. risky actions ask first and every action is logged. caches,
  pause, maintenance and sign-ins are per process. the presence is kept in the database, sent
  to every shard and again whenever one connects; other processes follow it within a minute.

Names link to the [FmTracker website](https://fm.elisiei.cc) (`FMTRACKER_WEB_URL`; set it empty
for none): usernames to their profile, artists, albums, tracks and genres to their pages, and
profiles and overviews get a button to theirs. Who Knows and crowns lists show each member's
mention in a server, then their FmTracker name; global lists only the name. A page whose links
would push it past Discord's 4000 characters is shown without them.

`name` autocompletes from what you and others have played; empty means what you're playing.
Buttons open private views; page buttons only work for whoever ran the command. Private femme
profiles never show up in anyone else's lists.

## Who Knows index

femme has no "plays of user X for artist Y", so ahorn indexes every linked user: a full rebuild
from their exact all-time counts of every artist, album and track they have played (pages
fetched four at a time; about 25 s for a 160k-play library) once a day, new
plays from their history every 15 minutes, and your own counts before any command that shows
them. History only shows plays newer than the last one counted, so each update also compares
femme's play total with the index's: plays synced or imported with past dates, or deleted ones,
trigger a full rebuild right away. Each update also checks femme's privacy setting, so a profile
made private leaves other people's lists within minutes. A link whose index work keeps failing
backs off (a minute, doubling, up to 6 hours) instead of holding up the queue.

Two femme changes leave totals alone, so updates cannot see them:
- **corrections** a user makes to their history show at their next daily rebuild, or at once
  with `/update`.
- **joined artists:** when femme joins an artist known under several names into one, its old id
  answers with the new one. The first time ahorn asks about the old id (Who Knows, an overview,
  `/plays`, autocomplete), it moves the counts to the new artist, forgets the old name and
  rebuilds everyone who had it, which also fixes the albums and tracks femme merged.

`/update` rebuilds on demand. "In this server" means members ahorn has seen use a command there (it runs without the
privileged members intent); members unseen for a week are checked with Discord and forgotten
once they've left.

## Caching

femme's answers are kept in memory briefly. Anything about a user's plays is keyed by the play
count femme reports live in the same command, so a new, synced or deleted play is never answered
from before it; lifetimes (5 minutes for time windows and catalog totals, 10 for all-time figures)
cover what the count cannot see. The owner's view of a private profile is cached apart from
everyone else's. Concurrent commands asking the same thing share one request. Now playing and
recent plays are always live. Each process has its own cache.

Server charts and crowns sum every member's counts, so they are kept for 5 minutes per server;
`/chart` images are kept as long as the list they show.

The social commands (`/whoknows`, `/globalwhoknows`, `/server`, `/crowns`, `/taste`,
`/neighbours`) take `canvas: true` for an image card of the same figures, with the same buttons
and menus under it; their pages stay images. Images are drawn a few at a time, as many as there
are CPUs, so a burst of them cannot slow every other command.

Every image is set in [Manrope](https://github.com/googlefonts/manrope). What Manrope lacks is
filled in character by character: [Noto Sans](https://notofonts.github.io/) for the rest of
Latin, Greek and Cyrillic (such as Kazakh, Tatar or Bashkir letters), and Noto Sans JP, SC and
KR for Japanese, Chinese and Korean. Han characters take the shapes of their language: Hangul
means Korean, kana Japanese, and characters only Simplified Chinese has mean Chinese. Pure Han
that tells nothing, such as 米津玄師, follows the other names in the same row, tile or card, then
the artist's country on `/fm` and Who Knows images, and is Japanese otherwise. All fonts are
under the SIL Open Font License (`internal/fonts/*-OFL.txt`); the CJK fonts add about 36 MB to
the binary.

## Scaling

- interactions run concurrently; no gateway intents and no caches. each one stops working after
  14 minutes, before its Discord token expires.
- the database pool holds 20 connections unless the URL sets `pool_max_conns`, so the indexer's
  workers cannot take every connection from commands.
- shards are auto-scaled. to split them across processes set `DISCORD_SHARD_COUNT`
  and `DISCORD_SHARD_IDS` per process, on any number of hosts sharing one PostgreSQL.
  migrations wait for each other on an advisory lock.
- reads with a linked token are not rate limited by femme. reads without one use the
  `client_id` API key limit, per bot IP.
- every process runs the indexer unless `AHORN_INDEXER=0`. running it in several is safe
  (rebuilds are idempotent, updates compare-and-swap a cursor), only redundant.
