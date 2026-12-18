<p align="center">
  <img src="cmd/controllarr/assets/favicon.png" width="140" alt="Controllarr Logo" />
</p>

<h1 align="center">Controllarr<br><br></h1>

<p align="center">
  <strong>One container that runs the chores across your homelab media stack.</strong>
</p>

<p align="center">
  Controllarr ties Prowlarr, Sonarr, Radarr, Plex, Seerr and qBittorrent together and handles the recurring jobs between them — on-demand indexer windows, upgrade and transcode notifications, scheduled Plex session kills, torrent maintenance, an upcoming-releases calendar, a Plex watch history, and Maintainerr-style cleanup collections — with a settings page to change it all while it runs.
</p>

---

## What it does

### Prowlarr — on-demand indexer enable
Listens on port **5678**. A GET to `/enable-prowlarr` enables all Prowlarr indexers for a configurable window (default 5 min), then restores only the default indexers. Hitting the endpoint while the window is active resets the timer.

### Radarr / Sonarr — upgrade notifications via ntfy
Receives Radarr webhook events at `POST /radarr-webhook` and Sonarr webhook events at `POST /sonarr-webhook`. Both apps require "On File Import" and "On File Upgrade" to be checked, so filtering is done server-side: only upgrades (`isUpgrade: true`) trigger an ntfy push. Fresh downloads are silently ignored.

### Sonarr / Radarr — upcoming calendar
Serves **`/calendar`** (also at `/`): a wall-calendar grid (Mon–Sun) of upcoming monitored Sonarr
episodes and Radarr **digital** releases — this week and the next four by default, with arrows to step
whole months (up to 2 back and 4 forward). Each item is its poster with the title under it and, for
episodes, the code (`2x01`): green for a premiere, red for a finale, blue otherwise. Several episodes
of a show on one day share one poster with the range (`2x01`–`2x10`). Something already downloaded
gets a green tick after its title. Today is highlighted. *All / Movies / Shows* tabs filter it (the
choice is remembered per browser); on phones the grid becomes a per-day list and one button cycles
the filter. Clicking an item opens it in Sonarr/Radarr. Posters are proxied through
`/calendar/poster` (the arr API key never reaches the browser) and cached in memory. Data is pulled
live from each app's `/api/v3` and cached for 5 minutes (`?nocache=1` to force). Each half is
optional — configure only Sonarr, only Radarr, or both.

### Plex — scheduled session kills
At configured times (e.g. midnight, 1am), kills active Plex sessions for specific users. Sends a message before terminating so they know it wasn't a crash.

On demand: `GET /plex/sessions[?user=name]` lists active streams as `[{"id","label","detail"}]` (what's playing, on which device, progress), and `POST /plex/stop?session=<id>` stops one of them. Made for a Dispatch "pick" button, so you can see which stream is which before stopping it.

### Plex — watch history
A lightweight replacement for Tautulli's history. The same 30s `/status/sessions` poll that drives the transcode alerts follows each stream; when it ends (gone for 3 polls), one line is appended to **`/logs/history/plays.jsonl`** ([JSON Lines](https://jsonlines.org): one JSON object per line, so saving a play is a plain append). Each line is one *session*: user, title, show, library, player, IP and LAN/remote, quality (e.g. `1080p HEVC`), stream decision (video only — an audio-only transcode counts as direct stream), start/stop, time actually played (pauses excluded), and where in the runtime it started and stopped. Sessions under a minute are dropped. Streams still playing are saved on shutdown (SIGTERM). Kept forever (~350 bytes a session).

**`/history`** shows it: *Now playing* on top (with a Stop button per stream), then plays grouped by day. Finished plays (90%+) get a ✓ and plays dropped without being resumed within two weeks are dimmed. Clicking a title lists every play of it (the whole show, for an episode). Rows have posters (the show's, for episodes) served by `/history/poster`: taken from Plex, or — for titles no longer in Plex — from Sonarr/Radarr's lookup search (TVDB/TMDB artwork), then shrunk and saved once to `/logs/history/posters` (~6 KB each) so it never has to be fetched again. Keys and tokens stay server-side. A user's consecutive sessions of the same item are joined into one play until it passes 90% (or two weeks go by), like Tautulli's grouping; the progress bar shows each session as its own coloured segment, and hovering (or tapping) it lists the sessions with their times and ranges. Video transcodes get a tag with red text, audio-only transcodes and plain container remuxes (“direct stream”) a grey one like the resolution; each explains itself on hover or tap. Filters live in a closed panel at the top of the page, one line of chips each: search (title, show, library, player, IP), user with watch time, media type, progress (unfinished / finished), period and stream (direct play / direct stream / video transcode / audio transcode) — all kept in the URL. *Rows per page* in that panel sets the default page length (50 / 100 / 250 / 500 / all; default 100, remembered in a cookie); `?n=` overrides it; `?format=json` returns the raw session records. Auto-refreshes every 60s. `PLEX_HISTORY=OFF` turns it off.

### Cleanup — Maintainerr-style collections
A lean replacement for [Maintainerr](https://github.com/Maintainerr/Maintainerr)'s collections, on when `SEERR_URL` is set.

**The rules are fixed and opinionated.** They are one household's rules, built in, not a rule editor. The idea:

- **Watched it? It goes.** Once everyone who requested something in Seerr has watched it, it leaves.
- **Nobody watched it? It goes too, just later.** A movie qualifies after a month on the server, a season a few weeks after its last episode arrived.
- **There's a grace period.** Whatever qualifies is queued, and deleted only weeks later, with the days left on its Plex poster in the meantime.
- **Asked for it again? It stays.** Anything requested again after the last watch waits for the new request to be watched.
- **Nothing is deleted until you say so.** It starts in shadow mode: it only shows what would go, and why.

The day counts and the three optional user names below can be changed (also on `/settings`), and **Keep** takes any item out for good. Beyond that the rules don't bend. If you want rules of your own (by rating, genre, file size, disk space, labels…), [Maintainerr](https://github.com/Maintainerr/Maintainerr) does all of that and is the better tool for it.

**Trying it:** set `SEERR_URL`/`SEERR_API_KEY` (plus the Plex and Sonarr settings it shares), leave `CLEANUP_DELETE` off and open `/cleanup`. Each collection shows what it would delete and when; pointing at a poster shows every check, ✓ or ✗, and **Test media** explains any title in the library. Days-left posters are on by default, so queued items get "N DAYS LEFT" on their Plex poster; set `CLEANUP_OVERLAYS=OFF` first if you'd rather Plex stayed untouched while you look. Once the collections hold what you expect, turn on *Delete when due* on `/settings` (or `CLEANUP_DELETE=ON`).

**The three collections**, as the rules have it (`/cleanup` shows the same in plain words, per collection):

- **Movies** — it qualifies when
  - everyone who requested it has watched it, or `CLEANUP_SHARED_USER` requested it and `CLEANUP_OWNER` watched it, or it has been on the server `CLEANUP_MOVIE_AGE_DAYS` (30);
  - **and** it was watched after the last request, or never watched, or is that old;
  - **or** `CLEANUP_ALWAYS_USER` requested it, whatever else.

  It is deleted `CLEANUP_MOVIE_DELAY_DAYS` (30) after qualifying, from Radarr with its files.
- **Ended shows** (per season) — it qualifies when
  - it was last watched `CLEANUP_WATCHED_DAYS` (15) ago, or never watched and its last episode came `CLEANUP_UNWATCHED_DAYS` (20) ago, or every requester (or the owner, for the shared user's requests) watched every episode, or nobody requested it and every episode is watched;
  - **and** it was watched after the last request, never watched, or not requested;
  - **and** the season has finished airing;
  - **and** the show has ended (or `CLEANUP_ALWAYS_USER` requested it).

  It is deleted `CLEANUP_SEASON_DELAY_DAYS` (15) after qualifying: the season's files, and the show too once no season is left.
- **Continuing shows** — the same, for shows still running that `CLEANUP_ALWAYS_USER` didn't request. The season's files are deleted and it is unmonitored; the show stays for its next season.

The user names are optional: leave them out and those rules simply aren't there.

Once a day at `CLEANUP_TIME` (default 01:00; a run missed while controllarr was down happens a minute after start) controllarr reads Plex (items and the whole watch history), Seerr (every request) and Sonarr (status and airing). Matching items enter their collection with that date; items that stop matching leave (unless added by hand, or a value couldn't be read this run). If any source fails, the run stops and nothing changes. State lives in `/logs/cleanup/state.json`.

**`/cleanup`** opens on one card per collection, three a row: a fan of the posters leaving soonest (the next one in front), how many are queued, their size and the next leave date. A *Kept* card joins them once something is kept. The last run, the Maintainerr comparison, **Test media** and **Run now** sit on one quiet line at the bottom of the screen. A card opens the collection: big posters (the season's own art for seasons) in the order they leave, anything already due first under its own *Due* header. Each poster has its days left on it, and the title, season, leave day and size under it; pointing at it (or tapping it) shows the episode count, a **Keep** button, and what the rules saw (requests, who watched, Sonarr status) with every check, ✓ or ✗. **Test media** (`/cleanup?c=test`) lists every movie and show in two columns, filtered as you type; pick one to see, for the movie or each season, which checks hold and whether it is in a collection, joins one on the next run, or doesn't qualify. Inside a collection, the closed panel at the top shows its rules in plain words (grouped as *Any of* / *And all of* / *Or*), then how long after qualifying an item is deleted, and **Add by hand**; **Keep** on a poster keeps an item out of every collection for good (undo it on the *Kept* card's page). With `MAINTAINERR_URL` set, each collection is compared with Maintainerr's and any difference is listed under *Not like Maintainerr*.

**Deleting** is off until `CLEANUP_DELETE=ON` (or *Delete when due* on `/settings`); until then it runs in shadow mode and items that are due only say so. When on, each run deletes what is due — at most 10, oldest first, the rest on the next run — the way Maintainerr handles the same collections: a movie is deleted from Radarr with its files; a season is unmonitored in Sonarr and its episode files deleted (in *Ended shows* the show goes too once nothing is left and Seerr has no other open request for it); then its requests are cleared in Seerr so it can be requested again, and Plex rescans the folder. Ten minutes after the last delete Plex is asked to clean bundles, so the deleted items' days-left posters go too (otherwise its weekly task does it). An item the rules no longer back that run waits (one added by hand goes anyway). If Radarr/Sonarr refuses, nothing else happens and the item stays queued. One ntfy message lists what each run deleted. **Delete** (bottom-right on a poster) deletes a queued item at once, after a confirm.

**Days-left posters:** everything queued gets "N DAYS LEFT" (or "LEAVING TODAY") written at the bottom of its poster in Plex, updated after every run and after a change on the page. The original is saved to `/logs/cleanup/overlays` first and put back once the item leaves its collection or is kept, or when `CLEANUP_OVERLAYS=OFF` (*Days-left posters* on `/settings`). **Purge posters** (under *Days-left posters* on `/settings`) puts every original back at once and turns Days-left posters off until you turn them on again. controllarr's own pages always show the original.

**Moving over from Maintainerr:** with `MAINTAINERR_URL` set, every collection is compared with Maintainerr's, and an item both hold takes Maintainerr's date, so it leaves on the day Maintainerr said it would. Turn Maintainerr's own deleting and poster overlays off (Settings → Overlays → reset restores the original posters) before switching `CLEANUP_DELETE` on, then drop `MAINTAINERR_URL`.

### qBittorrent — periodic maintenance
On a configurable interval, applies share limits and removes finished torrents that have exceeded a ratio or seed-time threshold (or whose tracker is unregistered). Torrents you tag `long` in qBittorrent seed for 90 days, and torrents you tag `short` for 60 hours, both with unlimited ratio (tags and limits configurable, `-1` meaning no limit).

`POST /qbit/tag` runs that maintenance right away: tags/limits, then removes torrents that hit their ratio/seed-time limit (or are unregistered).

### Settings
**`/settings`** changes, while running and without a restart, the env vars that are safe to change live, in the sidebar's order: Plex stop times, users, stop message and transcode alerts (when ntfy is set); the cleanup interval, whether it deletes, day counts and user names; the qBittorrent intervals, limits and tags; the Prowlarr default indexers and window; debug logging. Only parts that are set up are shown, each in its colour from `/logs`. The env vars stay the defaults: a value changed on the page is kept in `/logs/settings.json` and wins over its env var, also after a restart; set it back to the env value (the *Use it* link) and it drops out of the file. URLs, API keys and which parts are on stay env-only.

### Pages
`/calendar`, `/history`, `/cleanup`, `/logs` and `/settings` share one sidebar on wider screens; below 900px a bottom tab bar takes its place. Each page has its own colour (Calendar sky, History Plex yellow, Cleanup coral, Logs green, Settings red-coral). They are set in [Inter](https://rsms.me/inter/) (SIL OFL), bundled in the binary and served from `/fonts`, so no page loads anything from a font CDN. None of them has a login of its own: run Controllarr on your LAN, or behind the same reverse proxy / access control as your other arr services.

### Logging
Writes to `/logs/controllarr.log` (plain text, ANSI stripped). Lines older than 30 days are trimmed nightly.

Everything controllarr keeps lives in that one mount:

```
/logs/
  controllarr.log
  settings.json        only while a value on /settings differs from the env
  cleanup/             state.json, last-run.json, overlays.json, overlays/ (original posters)
  history/             plays.jsonl, posters/
```
The log is also viewable in the browser at **`/logs`** — colour-coded per subsystem, newest first,
auto-refreshing every 20s, with a search box that filters as you type (`?q=`); `?n=` sets how many
trailing lines to show (default 2000).

The log keeps to what happened: a delete, a torrent removed, a stream stopped, an upgrade, an error. `LOG_LEVEL=debug` (or *Debug logging* on `/settings`) adds the steps in between and the runs where nothing happened, which is meant for working out a problem rather than for every day.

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
      - PROWLARR_ENABLE_DURATION_MINUTES=5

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
      - PLEX_TRANSCODE_NOTIFY=ON
      - PLEX_HISTORY=ON

      # Cleanup — Maintainerr-style collections (optional, needs Plex and Sonarr above)
      - SEERR_URL=http://seerr:5055
      - SEERR_API_KEY=your-seerr-api-key
      - CLEANUP_OWNER=owner-plex-username
      - CLEANUP_SHARED_USER=shared-seerr-username
      - CLEANUP_ALWAYS_USER=seerr-username
      - CLEANUP_TIME=01:00
      - CLEANUP_DELETE=OFF
      - CLEANUP_OVERLAYS=ON
      - CLEANUP_MOVIE_AGE_DAYS=30
      - CLEANUP_MOVIE_DELAY_DAYS=30
      - CLEANUP_WATCHED_DAYS=15
      - CLEANUP_UNWATCHED_DAYS=20
      - CLEANUP_SEASON_DELAY_DAYS=15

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

A value changed on [`/settings`](#settings) wins over its env var here; the env var stays the default.

### General (optional)
| Variable | Default | Description |
|---|---|---|
| `LOG_LEVEL` | `info` | Set to `debug` to log every step, not just what changed: qBit runs and Plex stop times with nothing to do, each step of a cleanup delete, how many days-left posters changed, what was read and what's queued after each cleanup run, calendar fetches, webhooks that aren't upgrades, and every request that isn't a page view (webhooks, Dispatch buttons, the pages' forms) |

### Prowlarr (required)
| Variable | Default | Description |
|---|---|---|
| `PROWLARR_URL` | — | e.g. `http://192.168.1.10:9696` |
| `PROWLARR_API_KEY` | — | Settings → General |
| `PROWLARR_DEFAULT_INDEXERS` | — | Comma-separated names to keep enabled at idle |
| `PROWLARR_ENABLE_DURATION_MINUTES` | `5` | How long to keep all indexers enabled after a trigger, in minutes |

### Plex (optional — all or nothing)
| Variable | Default | Description |
|---|---|---|
| `PLEX_URL` | — | e.g. `http://192.168.1.10:32400` |
| `PLEX_TOKEN` | — | Plex auth token |
| `PLEX_STOP_TIMES` | — | Comma-separated `HH:MM` times to kill sessions |
| `PLEX_STOP_USERS` | — | Comma-separated usernames to target |
| `PLEX_STOP_MESSAGE` | *Session stopped by an automatic task…* | What the player shows when a scheduled stop ends a stream |
| `PLEX_TRANSCODE_NOTIFY` | `ON` | ntfy alert when any user's stream starts transcoding (needs `NTFY_URL`); `OFF` to disable |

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

### Cleanup (optional — on when `SEERR_URL` is set)
| Variable | Default | Description |
|---|---|---|
| `SEERR_URL` | — | e.g. `http://seerr:5055` |
| `SEERR_API_KEY` | — | Seerr → Settings → General. Required when `SEERR_URL` is set |
| `CLEANUP_OWNER` | — | Plex username the shared user watches on (with `CLEANUP_SHARED_USER`) |
| `CLEANUP_SHARED_USER` | — | Seerr user without a Plex account of their own: their requests count as watched once `CLEANUP_OWNER` has watched them |
| `CLEANUP_ALWAYS_USER` | — | Seerr/Plex user whose requests leave on schedule, watched or not (their running shows are handled as ended) |
| `CLEANUP_MOVIE_AGE_DAYS` | `30` | A movie qualifies after this long on the server |
| `CLEANUP_MOVIE_DELAY_DAYS` | `30` | Days a movie stays queued before it is due |
| `CLEANUP_WATCHED_DAYS` | `15` | A season qualifies this long after its last watch |
| `CLEANUP_UNWATCHED_DAYS` | `20` | An unwatched season qualifies this long after its last episode came |
| `CLEANUP_SEASON_DELAY_DAYS` | `15` | Days a season stays queued before it is due |
| `CLEANUP_TIME` | `01:00` | When the rules run each day |
| `CLEANUP_DELETE` | `OFF` | `ON` deletes what is due; needs `RADARR_URL`, or Cleanup stays off. `OFF` is shadow mode |
| `CLEANUP_OVERLAYS` | `ON` | Writes the days left on the Plex poster of everything queued; `OFF` puts the originals back |
| `MAINTAINERR_URL` | — | Optional, for moving over from Maintainerr: compare with its collections and take its dates (no API key needed) |

Uses `PLEX_URL`/`PLEX_TOKEN` (the server owner's token, so the watch history covers every user), `SONARR_URL`/`SONARR_API_KEY`, and for deleting movies `RADARR_URL`/`RADARR_API_KEY`. The names are optional; without them those rules are simply left out.

### Other
| Variable | Description |
|---|---|
| `TZ` | Timezone for Plex stop times and calendar day/airtime grouping (e.g. `Europe/London`) |

---

<p align="center">
  <sub>Fully vibecoded</sub>
</p>
