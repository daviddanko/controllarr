<p align="center">
  <img src="cmd/controllarr/assets/favicon.png" width="140" alt="Controllarr Logo" />
</p>

<h1 align="center">Controllarr<br><br></h1>

<p align="center">
  <strong>One container that runs the chores across your homelab media stack.</strong>
</p>

<p align="center">
  Controllarr ties Prowlarr, Sonarr, Radarr, Plex, and qBittorrent together and handles the recurring jobs between them — on-demand indexer windows, upgrade notifications, scheduled Plex session kills, torrent maintenance, and an upcoming-releases calendar.
</p>

---

## What it does

### Prowlarr — on-demand indexer enable
Listens on port **5678**. A GET to `/enable-prowlarr` enables all Prowlarr indexers for a configurable window (default 5 min), then restores only the default indexers. Hitting the endpoint while the window is active resets the timer.

### Radarr / Sonarr — upgrade notifications via ntfy
Receives Radarr webhook events at `POST /radarr-webhook` and Sonarr webhook events at `POST /sonarr-webhook`. Both apps require "On File Import" and "On File Upgrade" to be checked, so filtering is done server-side: only upgrades (`isUpgrade: true`) trigger an ntfy push. Fresh downloads are silently ignored.

### Sonarr / Radarr — upcoming calendar
Serves a plain HTML page at **`/calendar`** (also at `/`): a month-style wall-calendar grid
(Mon–Sun) of upcoming Sonarr episodes and Radarr
**digital** releases. Each item shows its poster, tinted cyan for TV and amber for movies; monitored
items only; ones already downloaded are dimmed with a tick. On narrow screens the grid collapses to a
per-day list. Posters are proxied through `/calendar/poster` (the arr API key never reaches the
browser) and cached in memory. Calendar data is pulled live from each app's `/api/v3` and cached for
5 minutes (`?nocache=1` to force). Header arrows step between months — up to 2 back and 4 forward.
Each half is optional — configure only Sonarr, only Radarr, or
both. The page has no auth of its own; put it behind the same reverse proxy / access control as your
other arr services.

### Plex — scheduled session kills
At configured times (e.g. midnight, 1am), kills active Plex sessions for specific users. Sends a message before terminating so they know it wasn't a crash.

On demand: `GET /plex/sessions[?user=name]` lists active streams as `[{"id","label","detail"}]` (what's playing, on which device, progress), and `POST /plex/stop?session=<id>` stops one of them. Made for a Dispatch "pick" button, so you can see which stream is which before stopping it.

### Plex — watch history
A lightweight replacement for Tautulli's history. The same 30s `/status/sessions` poll that drives the transcode alerts follows each stream; when it ends (gone for 3 polls), one line is appended to **`/logs/plex-history.jsonl`** ([JSON Lines](https://jsonlines.org): one JSON object per line, so saving a play is a plain append). Each line is one *session*: user, title, show, library, player, IP and LAN/remote, quality (e.g. `1080p HEVC`), stream decision (video only — an audio-only transcode counts as direct stream), start/stop, time actually played (pauses excluded), and where in the runtime it started and stopped. Sessions under a minute are dropped. Streams still playing are saved on shutdown (SIGTERM). Kept forever (~350 bytes a session).

**`/history`** shows it: *Now playing* on top (with a Stop button per stream), then plays grouped by day. Finished plays (90%+) get a ✓ and plays dropped without being resumed within two weeks are dimmed. Clicking a title lists every play of it (the whole show, for an episode). Rows have posters (the show's, for episodes) served by `/history/poster`: taken from Plex, or — for titles no longer in Plex — from Sonarr/Radarr's lookup search (TVDB/TMDB artwork), then shrunk and saved once to `/logs/posters` (~6 KB each) so it never has to be fetched again. Keys and tokens stay server-side. A user's consecutive sessions of the same item are joined into one play until it passes 90% (or two weeks go by), like Tautulli's grouping; the progress bar shows each session as its own coloured segment, and hovering (or tapping) it lists the sessions with their times and ranges. Video transcodes get a tag with red text, audio-only transcodes and plain container remuxes (“direct stream”) a grey one like the resolution; each explains itself on hover or tap. Filters live in a sidebar (a collapsible panel on phones): search (title, show, library, player, IP), user with watch time, media type, progress (unfinished / finished), period and stream (direct play / direct stream / video transcode / audio transcode) — all kept in the URL. *Rows per page* at the bottom of the sidebar sets the default page length (50 / 100 / 250 / 500 / all; default 100, remembered in a cookie); `?n=` overrides it; `?format=json` returns the raw session records. Auto-refreshes every 60s. `PLEX_HISTORY=false` turns it off. No auth of its own — keep it behind your reverse proxy like `/calendar`.

### Cleanup — Maintainerr-style collections (shadow mode)
A lean replacement for [Maintainerr](https://github.com/Maintainerr/Maintainerr)'s rules and collections. It turns on when **`/logs/cleanup.yaml`** exists. Each collection names a Plex library, a media type (`MOVIES` or `SEASONS`), how many days an item stays in before it is due (`deleteAfterDays`), what happens then (`delete`, or for seasons `delete-show-if-empty`), and its `rules` — **pasted unchanged from a Maintainerr rule export**. They are evaluated the way Maintainerr does it: sections left to right, joined by their first condition's AND/OR; a missing value never matches; text ignores case.

Every `CLEANUP_INTERVAL_HOURS` (default 6, first run a minute after start) controllarr reads Plex (items and the whole watch history), Seerr (every request) and Sonarr (series status and airing), then: matching items enter their collection with that date, items that stop matching leave (unless added by hand, or a value couldn't be read this run). If any source fails, the run stops and nothing changes. State is kept in `/logs/cleanup.json`.

**`/cleanup`** shows a card per collection (items, size, delay), then every item with its days left and a **why** that lists each rule with the values it saw. **Keep** excludes an item from every collection for good (undo under *Kept*); **Add by hand** puts any library item in a collection. With `MAINTAINERR_URL` set, each collection is compared with Maintainerr's collection of the same name and every difference is listed.

**Shadow mode:** nothing is deleted yet. Items that are due only say so, so it can run beside Maintainerr until both agree.

Supported values: `Plex.seenBy`, `addDate`, `lastViewedAt`, `viewCount`, `sw_episodes`, `sw_viewedEpisodes`, `sw_lastEpisodeAddedAt`, `sw_allEpisodesSeenBy`, `sw_allEpisodesSeenBySinceAdded`; `Seerr.addUser`, `requestDate`, `isRequested`; `Sonarr.status`, `unaired_episodes`. Anything else is refused when the file loads.

```yaml
collections:
  - name: Movies
    description: Watched by everyone who asked for it, or here for 30 days
    library: Movies
    mediaType: MOVIES
    deleteAfterDays: 30
    action: delete
    rules:
      - "0":
          - firstValue: Plex.seenBy
            action: CONTAINS_ALL
            lastValue: Seerr.addUser
      - "1":
          - operator: OR
            firstValue: Plex.addDate
            action: BEFORE
            customValue: {type: custom_days, value: "30"}
```

### qBittorrent — periodic maintenance
On a configurable interval, applies share limits and removes finished torrents that have exceeded a ratio or seed-time threshold (or whose tracker is unregistered). Torrents you tag `long` in qBittorrent seed for 90 days, and torrents you tag `short` for 60 hours, both with unlimited ratio (tags and limits configurable, `-1` meaning no limit).

`POST /qbit/tag` runs that maintenance right away: tags/limits, then removes torrents that hit their ratio/seed-time limit (or are unregistered).

### Pages
`/calendar`, `/history`, `/cleanup` and `/logs` link to each other from the header; on phones they share a bottom tab bar.

### Logging
Writes to `/logs/controllarr.log` (plain text, ANSI stripped). Lines older than 30 days are trimmed nightly.
The log is also viewable in the browser at **`/logs`** — colour-coded per subsystem, newest first,
auto-refreshing every 20s. `?q=` filters by substring, `?n=` sets how many trailing lines to show
(default 2000), `?raw=1` serves the plain file. Like `/calendar`, it has no auth of its own — keep it
behind your reverse proxy / access control.

---

## docker-compose.yml

```yaml
services:
  controllarr:
    image: daviddanko/controllarr:latest
    container_name: controllarr
    restart: unless-stopped
    ports:
      - "5678:5678"
    environment:
      - TZ=Europe/London
      - LOG_LEVEL=info

      # Prowlarr (required)
      - PROWLARR_URL=http://prowlarr:9696
      - PROWLARR_API_KEY=your-prowlarr-api-key
      - PROWLARR_DEFAULT_INDEXERS=indexer1,indexer2
      - PROWLARR_ENABLE_DURATION_SECONDS=300

      # Radarr / Sonarr — upgrade notifications via ntfy (optional)
      - NTFY_URL=https://ntfy.example.com/your-topic

      # Sonarr / Radarr — /calendar page (optional, each half independent)
      - SONARR_URL=http://sonarr:8989
      - SONARR_API_KEY=your-sonarr-api-key
      - RADARR_URL=http://radarr:7878
      - RADARR_API_KEY=your-radarr-api-key
      # browser-facing URLs for calendar click-through, if different from the above
      # - SONARR_PUBLIC_URL=https://sonarr.example.com
      # - RADARR_PUBLIC_URL=https://radarr.example.com

      # Plex — scheduled session kills (optional, all or nothing)
      - PLEX_URL=http://plex:32400
      - PLEX_TOKEN=your-plex-token
      - PLEX_STOP_TIMES=23:00
      - PLEX_STOP_USERS=user1,user2
      - PLEX_TRANSCODE_NOTIFY=true

      # qBittorrent — periodic maintenance (optional)
      - QBIT_URL=http://qbittorrent:8080
      - QBIT_API_KEY=your-qbit-api-key
      - QBIT_INTERVAL_HOURS=4
      - QBIT_MAX_SEED_DAYS=30
      - QBIT_MAX_RATIO=1.5
      - QBIT_LONG_TAG=long
      - QBIT_LONG_SEED_DAYS=90
      - QBIT_LONG_RATIO=-1
      - QBIT_SHORT_TAG=short
      - QBIT_SHORT_SEED_HOURS=60
      - QBIT_SHORT_RATIO=-1
    volumes:
      - ./logs:/logs
```

---

## Environment variables

### General (optional)
| Variable | Default | Description |
|---|---|---|
| `LOG_LEVEL` | `info` | Set to `debug` to log routine heartbeat lines (qBit maintenance runs, Plex next-stop times, skipped/untargeted sessions) that are otherwise suppressed |

### Prowlarr (required)
| Variable | Default | Description |
|---|---|---|
| `PROWLARR_URL` | — | e.g. `http://192.168.1.10:9696` |
| `PROWLARR_API_KEY` | — | Settings → General |
| `PROWLARR_DEFAULT_INDEXERS` | — | Comma-separated names to keep enabled at idle |
| `PROWLARR_ENABLE_DURATION_SECONDS` | `300` | How long to keep all indexers enabled after a trigger |

### Plex (optional — all or nothing)
| Variable | Default | Description |
|---|---|---|
| `PLEX_URL` | — | e.g. `http://192.168.1.10:32400` |
| `PLEX_TOKEN` | — | Plex auth token |
| `PLEX_STOP_TIMES` | — | Comma-separated `HH:MM` times to kill sessions |
| `PLEX_STOP_USERS` | — | Comma-separated usernames to target |
| `PLEX_TRANSCODE_NOTIFY` | `true` | ntfy alert when any user's stream starts transcoding (needs `NTFY_URL`); `false` to disable |

### qBittorrent (optional)
| Variable | Default | Description |
|---|---|---|
| `QBIT_URL` | — | e.g. `http://192.168.1.10:8080` |
| `QBIT_API_KEY` | — | qBittorrent Web UI API key |
| `QBIT_INTERVAL_HOURS` | `4` | How often to run maintenance |
| `QBIT_MAX_SEED_DAYS` | `30` | Remove torrents seeded longer than this |
| `QBIT_MAX_RATIO` | `1.5` | Remove torrents that hit this ratio |
| `QBIT_LONG_TAG` | `long` | Torrents with this qBittorrent tag get the long limits below instead of the defaults (applied in qBittorrent and used for removal). Unregistered torrents are still cleaned up. |
| `QBIT_LONG_SEED_DAYS` | `90` | Seed-time limit for long-tagged torrents, in days; `-1` = unlimited |
| `QBIT_LONG_RATIO` | `-1` | Ratio limit for long-tagged torrents; `-1` = unlimited |
| `QBIT_SHORT_TAG` | `short` | Torrents with this tag get the short limits below — for torrents you only want to seed briefly. Wins over the long tag if a torrent has both. |
| `QBIT_SHORT_SEED_HOURS` | `60` | Seed-time limit for short-tagged torrents, in hours; `-1` = unlimited |
| `QBIT_SHORT_RATIO` | `-1` | Ratio limit for short-tagged torrents; `-1` = unlimited |

### Radarr / Sonarr (optional)
| Variable | Description |
|---|---|
| `NTFY_URL` | Full ntfy topic URL, e.g. `https://ntfy.example.com/my-topic`. Used for Radarr/Sonarr upgrade notifications and, if set, also pushes any logged error from Prowlarr/Plex/qBit/Radarr/Sonarr |

**Radarr setup:** Settings → Connect → Add → Webhook
- URL: `http://controllarr:5678/radarr-webhook` (use the Docker service name if in the same stack)
- Method: POST
- Triggers: check **On File Import** and **On File Upgrade** (both required by Radarr)

**Sonarr setup:** Settings → Connect → Add → Webhook
- URL: `http://controllarr:5678/sonarr-webhook` (use the Docker service name if in the same stack)
- Method: POST
- Triggers: check **On File Import** and **On File Upgrade** (both required by Sonarr)

Upgrades are filtered server-side — only `isUpgrade: true` events send an ntfy push.

### Sonarr / Radarr — calendar page (optional)
| Variable | Default | Description |
|---|---|---|
| `SONARR_URL` | — | e.g. `http://192.168.1.10:8989`. Enables the Sonarr half of `/calendar` |
| `SONARR_API_KEY` | — | Settings → General. Required when `SONARR_URL` is set |
| `SONARR_PUBLIC_URL` | `SONARR_URL` | Browser-facing URL for calendar title click-through, when it differs from the internal `SONARR_URL` |
| `RADARR_URL` | — | e.g. `http://192.168.1.10:7878`. Enables the Radarr half of `/calendar` |
| `RADARR_API_KEY` | — | Settings → General. Required when `RADARR_URL` is set |
| `RADARR_PUBLIC_URL` | `RADARR_URL` | Browser-facing URL for calendar title click-through, when it differs from the internal `RADARR_URL` |

### Cleanup (optional — on when `/logs/cleanup.yaml` exists)
| Variable | Default | Description |
|---|---|---|
| `SEERR_URL` | — | e.g. `http://seerr:5055`. Needed for `Seerr.*` rule values |
| `SEERR_API_KEY` | — | Seerr → Settings → General. Required when `SEERR_URL` is set |
| `MAINTAINERR_URL` | — | Optional: compare each collection with Maintainerr's of the same name |
| `CLEANUP_INTERVAL_HOURS` | `6` | How often the rules run |
| `CLEANUP_CONFIG` | `/logs/cleanup.yaml` | Where the rules live |

Uses `PLEX_URL`/`PLEX_TOKEN` (the token's owner must be the server owner, so the watch history covers every user) and `SONARR_URL`/`SONARR_API_KEY` for `SEASONS` collections.

### Other
| Variable | Description |
|---|---|
| `TZ` | Timezone for Plex stop times and calendar day/airtime grouping (e.g. `Europe/London`) |

---

<p align="center">
  <sub>Fully vibecoded</sub>
</p>
