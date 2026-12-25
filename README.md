# ahorn

discord bot for fmtracker.

## Setup

```sh
cp .env.example .env
export DISCORD_TOKEN=...
go run .
```

## Docker

```sh
docker build -t ahorn .
docker run -d --restart unless-stopped --env-file .env -e AHORN_DB_PATH=/data/ahorn.db -v ahorn-data:/data ahorn
```

The `ahorn-data` volume holds the sign-ins of the users in plain text, so keep it private and do not delete it.
Inside a container, `127.0.0.1` is the container itself, so set `FEMME_API_URL` to an address that reaches femme
from there.
