# spotify-discover-weekly-sync

A small Go service (shipped as a Docker container) that archives your Spotify
**Discover Weekly** into a dated playlist once per week, and emails you when a
new one is created.

Every run it:

1. Computes the **Monday** of the current week in your timezone (`TZ`, default
   `Europe/Prague`).
2. Looks for a playlist named `DW - <that Monday>` (e.g. `DW - 2026-06-15`).
3. If it **already exists** → does nothing, sends no email.
4. If it **doesn't** → reads the current *Discover Weekly* tracks, creates the
   dated playlist, copies the tracks in, and (if configured) emails you with a
   link to **last week's** archived playlist.

Because Spotify refreshes Discover Weekly every Monday, the first run on/after
Monday creates that week's archive; subsequent runs the same week are no-ops.
The loop runs every `CHECK_INTERVAL` (default 6h), so it's resilient to the
container being down at the exact moment Spotify updates.

## ⚠️ About the "discover weekly" folder

The Spotify **Web API has no concept of folders** — folders exist only in the
desktop/mobile apps and are not exposed by the API. A service therefore cannot
create a playlist *inside* a folder, nor list a folder's contents.

This app works around that by identifying weekly playlists **by name**
(`DW - YYYY-MM-DD`) across your whole account, which gives the exact
"one per week, never duplicated" behavior you want. If you like keeping them in
a folder, just drag the created playlists into your *discover weekly* folder in
the Spotify app — the app will still find them by name next week.

## Configuration

All config is via environment variables (see [`.env.example`](.env.example)):

| Variable | Required | Default | Description |
|---|---|---|---|
| `SPOTIFY_CLIENT_ID` | ✅ | — | Spotify app client id |
| `SPOTIFY_CLIENT_SECRET` | ✅ | — | Spotify app client secret |
| `SPOTIFY_REFRESH_TOKEN` | ✅ | — | Long-lived refresh token (see below) |
| `TZ` | | `Europe/Prague` | Timezone for the week boundary (week starts Monday) |
| `CHECK_INTERVAL` | | `6h` | How often the sync loop runs |
| `DISCOVER_WEEKLY_NAME` | | `Discover Weekly` | Source playlist name |
| `PLAYLIST_PREFIX` | | `DW -` | Prefix for archives; joined to the date with a space |
| `LOG_LEVEL` | | `info` | `debug` / `info` / `warn` / `error` |
| `HEALTH_ADDR` | | `:8080` | Address for the health HTTP server |
| `SMTP_HOST` | | — | Enables email when set (with `MAIL_TO`) |
| `SMTP_PORT` | | `587` | |
| `SMTP_USER` / `SMTP_PASSWORD` | | — | SMTP auth (omit for unauthenticated relays) |
| `MAIL_FROM` | | `SMTP_USER` | From address |
| `MAIL_TO` | | — | Recipient(s), comma-separated |

## Getting a refresh token (one time)

1. Create an app at <https://developer.spotify.com/dashboard>. Note the
   **Client ID** and **Client Secret**, and add a Redirect URI, e.g.
   `http://127.0.0.1:8888/callback`.
2. Authorize with these scopes:
   `playlist-read-private playlist-modify-private playlist-modify-public`.
   Open this URL in a browser (replace `CLIENT_ID`):

   ```
   https://accounts.spotify.com/authorize?response_type=code&client_id=CLIENT_ID&scope=playlist-read-private%20playlist-modify-private%20playlist-modify-public&redirect_uri=http://127.0.0.1:8888/callback
   ```

   Approve, then copy the `code` query param from the redirect URL.
3. Exchange the code for tokens (replace placeholders):

   ```bash
   curl -s -X POST https://accounts.spotify.com/api/token \
     -u "CLIENT_ID:CLIENT_SECRET" \
     -d grant_type=authorization_code \
     -d code=THE_CODE \
     -d redirect_uri=http://127.0.0.1:8888/callback
   ```

   The JSON response contains `refresh_token` — put it in `SPOTIFY_REFRESH_TOKEN`.

## Running (Docker)

```bash
cp .env.example .env   # then fill it in
docker compose up -d --build
docker compose logs -f
```

Or with plain Docker:

```bash
docker build -t spotify-discover-weekly-sync .
docker run -d --name dw-sync --env-file .env -p 8080:8080 \
  spotify-discover-weekly-sync
```

## Healthcheck

The container exposes `GET /health`, which pings the Spotify API (result cached
for 30s) and returns `200` + `{"status":"ok","spotify_reachable":true}` when
reachable, or `503` otherwise.

The Docker `HEALTHCHECK` runs the binary with `--healthcheck`, which probes that
endpoint locally and exits `0`/`1` — so no `curl`/`wget` is needed in the image.

```bash
curl localhost:8080/health
docker inspect --format '{{.State.Health.Status}}' dw-sync
```

## Logs

Structured JSON logs via `slog` go to stdout (`docker compose logs -f`). Set
`LOG_LEVEL=debug` for per-request detail. Key events: config loaded, each sync
pass start, whether the week's playlist already existed, source found, tracks
read/added, playlist created, and email sent/skipped.
