# discover weakly

> *every week, forever*

A mobile-first PWA that **archives every Discover Weekly you've ever had** into
Postgres and lets you go back through time and play them — on any of your
Spotify Connect devices, steered with a little joystick.

It grew out of a small Go sync service. That service is still in here (the
Monday snapshot loop), but now it:

- is **multi-user** — you log in with Spotify in the app; your refresh token is
  stored per account in Postgres,
- **snapshots Discover Weekly into the database** every week (tracks + cover
  art + metadata), instead of only creating Spotify playlists,
- **optionally** still mirrors each week into a dated Spotify playlist
  (`DW - YYYY-MM-DD`) — now a per-user toggle in Settings,
- serves the **PWA** and a small **JSON API** for the app, including playback
  control.

## How it works

1. **Log in** with Spotify in the app. We store your refresh token against your
   Spotify user id and take a first snapshot immediately.
2. Every `CHECK_INTERVAL` (default 6h) the sync loop, for each user, computes
   the **Monday** of the current week (in `TZ`) and, if that week isn't
   archived yet, reads the current *Discover Weekly* and stores it.
3. The app shows your weeks as a **horizontally-swipeable grid**: columns are
   weeks (older on the left, newer on the right), rows are songs.
4. Tap a song to play it on your selected device; use the **joystick** to play
   through the grid in any direction, with four **loop modes**.

### The joystick & loop modes

The play button (bottom-left) is also a joystick:

- **Tap** it to play/pause. With nothing playing, it starts the week you're
  looking at, from the top.
- **Drag** it past its edge in a direction to start playing that way through the
  grid: **down/up** walk the current week, **left/right** move to the previous /
  next week.

The round button on the bottom-right cycles the loop mode:

| Mode | Icon | Behaviour |
|---|---|---|
| Repeat song | 🔂 | Loop the current song. |
| Repeat week | 🔁 | Loop this week's playlist. |
| Through time | ♾️ | Flow across weeks — into the past or the future, wrapping around. |
| Snake | 🐍 | The playhead wanders the grid like the snake game; +1 per song, with a trail. |

The bottom-middle chip shows the **playback device**; tap it to pick another
Spotify Connect device.

> Playback control needs **Spotify Premium** and an active device somewhere
> (phone, desktop, speaker). If nothing is active, open Spotify on a device and
> pick it in the chip.

## Configuration

All config is via environment variables (see [`.env.example`](.env.example)):

| Variable | Required | Default | Description |
|---|---|---|---|
| `SPOTIFY_CLIENT_ID` | ✅ | — | Spotify app client id |
| `SPOTIFY_CLIENT_SECRET` | ✅ | — | Spotify app client secret |
| `DATABASE_URL` | ✅ | — | Postgres DSN (set automatically in compose) |
| `SPOTIFY_REDIRECT_URL` | | derived from request | OAuth callback; must be registered with Spotify |
| `SESSION_SECRET` | | derived from client secret | Signs session cookies |
| `TZ` | | `Europe/Prague` | Timezone for the week boundary (week starts Monday) |
| `CHECK_INTERVAL` | | `6h` | How often the sync loop runs over all users |
| `DISCOVER_WEEKLY_NAME` | | `Discover Weekly` | Source playlist name |
| `PLAYLIST_PREFIX` | | `DW -` | Prefix for mirrored playlists |
| `LISTEN_ADDR` | | `:8080` | Address for the HTTP server (app + API + health) |
| `LOG_LEVEL` | | `info` | `debug` / `info` / `warn` / `error` |
| `SMTP_HOST` … `MAIL_TO` | | — | Optional email on new mirrored playlist (see `.env.example`) |

### Spotify app setup

1. Create an app at <https://developer.spotify.com/dashboard>; note the
   **Client ID** and **Client Secret**.
2. Add the **Redirect URI** exactly:
   `https://discover-weakly.michondr.space/auth/callback`
   (or whatever host you serve from + `/auth/callback`).
3. The app requests these scopes automatically on login:
   `playlist-read-private user-read-playback-state user-modify-playback-state
   user-library-read user-library-modify`. The library scopes let the grid show
   which songs are already in your library and let you like/un-like them from a
   card. (Existing accounts must log out and back in once to grant the new
   scopes.)

## Running

```bash
cp .env.example .env    # fill in SPOTIFY_CLIENT_ID / SECRET and POSTGRES_PASSWORD
docker compose up -d --build
docker compose logs -f
```

Compose brings up two services: `app` (this binary) and `db` (Postgres 16,
persisted in the `db-data` volume). The `app` is wired for **Traefik** on an
external `proxy` network with a route for `discover-weakly.michondr.space`.

If you don't use Traefik, drop the `labels`/`networks` on the `app` service and
publish a port instead (e.g. `ports: ["8080:8080"]`).

## Healthcheck

`GET /health` pings Postgres and returns `200` when reachable, `503` otherwise.
The Docker `HEALTHCHECK` runs the binary with `--healthcheck`, which probes that
endpoint locally.

## API (used by the PWA)

All `/api/*` routes require the session cookie set at login.

| Method & path | Purpose |
|---|---|
| `GET /auth/login` → `GET /auth/callback` | Spotify OAuth |
| `POST /auth/logout` | Clear session |
| `GET /api/me` | Current account + settings |
| `PUT /api/settings` | Toggle `create_playlists` |
| `GET /api/weeks` | All archived weeks with tracks (the grid) |
| `POST /api/sync` | Sync this week now |
| `GET /api/player` | Current playback state |
| `GET /api/player/devices` | Spotify Connect devices |
| `PUT /api/player/play` \| `/pause` \| `/repeat` | Playback control |

## Notes

- The Spotify Web API has **no concept of folders**, so mirrored weeks are
  identified by name (`DW - YYYY-MM-DD`) across the whole account. Drag them
  into a folder in the Spotify app if you like; the sync still finds them.
- Structured JSON logs via `slog` go to stdout. `LOG_LEVEL=debug` adds
  per-request detail.
