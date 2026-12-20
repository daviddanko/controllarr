<p align="center">
  <img src="cmd/controllarr/assets/mark.png" width="140" alt="Controllarr Logo" />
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
Receives Radarr webhook events at `POST /radarr-webhook` and Sonarr webhook events at `POST /sonarr-webhook`. Both apps require "On File Import" and "On File Upgrade" to be checked, so filtering is done server-side: only upgrades (`isUpgrade: true`) trigger an ntfy push. Fresh downloads get no push (from Sonarr they feed the [new-episode emails](#seerr--sonarr--new-episode-emails)).

### Seerr / Sonarr — new-episode emails
Seerr emails a requester once, when the season they requested first turns up. A show still airing then adds an episode every week without a word, and whoever doesn't check Plex misses them. For the Seerr users in `seerr.episode_emails`, controllarr sends that email itself when Sonarr imports a new episode (not an upgrade) of a show they requested:

- It's sent **as Seerr**: the same sender and SMTP server, read from Seerr's settings when it's sent (so no mail settings or passwords of its own). The email itself is short: a line saying what's new, a card with the show's poster (attached, so it shows where remote images are blocked), name, year and the new episodes, an *Open in Seerr* button when Seerr's Application URL is set, and a line saying why it came. The subject reads *New episode of Show: S02E10 Title*, or *3 new episodes of Show*.
- It goes only to users whose Seerr notification settings let *Request Available* emails through, as Seerr checks it: a user who never saved notification settings in Seerr gets every email, one who did gets only the types ticked. Nothing is sent while Seerr's email agent is off.
- It's sent 10 minutes after the last import, so a batch of episodes is one email and Plex has had time to scan them.
- The first files of a season the user requested are left out, because Seerr sends its own email for those. Episodes of a season they didn't request (one that downloaded by itself, see `cleanup.new_seasons_for`) are emailed from the first.
- Each episode is emailed to each user once. The queue and what was sent are kept in `/config/episode-emails.json`, so a restart doesn't lose them. A failure (Seerr, Sonarr or the mail server) is retried every 30 minutes, 4 tries at most.

Every email, and every one not sent with the reason (Seerr's own email covers it, Request Available off, no address), is logged as a `Seerr email:` line, in Seerr's indigo on `/logs`.

Needs `seerr.url` and `sonarr.url`, with Sonarr's webhook pointed at `/sonarr-webhook` with *On File Import* ticked (as above). Requests that are pending, declined or 4K don't count.

### Sonarr / Radarr — upcoming calendar
Serves **`/calendar`** (also at `/`): a wall-calendar grid (Mon–Sun) of upcoming monitored Sonarr
episodes and Radarr **digital** releases — this week and the next four by default, with arrows to step
whole months (up to 2 back and 4 forward). Each item is its poster with the title under it and, for
episodes, the code (`2x01`): green for a premiere, red for a finale, blue otherwise. Several episodes
of a show on one day share one poster with the range (`2x01`–`2x10`). Something already downloaded
gets a green tick after its title. Today is highlighted. *All / Movies / Shows* tabs filter it (the
choice is remembered per browser); on phones the grid becomes a per-day list that opens at today (past days
appear when you scroll up from the top) and one button cycles the filter. Clicking an item opens it in Sonarr/Radarr. Posters are proxied through
`/calendar/poster` (the arr API key never reaches the browser) and cached in memory. Data is pulled
live from each app's `/api/v3` and cached for 5 minutes (`?nocache=1` to force). Each half is
optional — configure only Sonarr, only Radarr, or both.

### Plex — scheduled session kills
At configured times (e.g. midnight, 1am), kills active Plex sessions for specific users. Sends a message before terminating so they know it wasn't a crash.

On demand: `GET /plex/sessions[?user=name]` lists active streams as `[{"id","label","detail"}]` (what's playing, on which device, progress), and `POST /plex/stop?session=<id>` stops one of them. Made for a Dispatch "pick" button, so you can see which stream is which before stopping it.

### Plex — watch history
A lightweight replacement for Tautulli's history. The same 30s `/status/sessions` poll that drives the transcode alerts follows each stream; when it ends (gone for 3 polls), one line is appended to **`/config/history/plays.jsonl`** ([JSON Lines](https://jsonlines.org): one JSON object per line, so saving a play is a plain append). Each line is one *session*: user, title, show, library, player, IP and LAN/remote, quality (e.g. `1080p HEVC`), stream decision (video only — an audio-only transcode counts as direct stream), start/stop, time actually played (pauses excluded), and where in the runtime it started and stopped. Sessions under a minute are dropped. Streams still playing are saved on shutdown (SIGTERM). Kept forever (~350 bytes a session).

**`/history`** shows it: *Now playing* on top (with a Stop button per stream), then plays grouped by day. Finished plays (90%+) get a ✓ and plays dropped without being resumed within two weeks are dimmed. Clicking a title lists every play of it (the whole show, for an episode). Rows have posters (the show's, for episodes) served by `/history/poster`: taken from Plex, or — for titles no longer in Plex — from Sonarr/Radarr's lookup search (TVDB/TMDB artwork), then shrunk and saved once to `/config/history/posters` (~6 KB each) so it never has to be fetched again. Keys and tokens stay server-side. A user's consecutive sessions of the same item are joined into one play until it passes 90% (or two weeks go by), like Tautulli's grouping; the progress bar shows each session as its own coloured segment, and hovering (or tapping) it lists the sessions with their times and ranges. Video transcodes get a tag with red text, audio-only transcodes and plain container remuxes (“direct stream”) a grey one like the resolution; each explains itself on hover or tap. Filters live in a closed panel at the top of the page, one line of chips each: search (title, show, library, player, IP), user with watch time, media type, progress (unfinished / finished), period and stream (direct play / direct stream / video transcode / audio transcode) — all kept in the URL. *Rows per page* in that panel sets the default page length (50 / 100 / 250 / 500 / all; default 100, remembered in a cookie); `?n=` overrides it; `?format=json` returns the raw session records. Auto-refreshes every 60s. `plex.history: false` turns it off.

### Cleanup — Maintainerr-style collections
A lean replacement for [Maintainerr](https://github.com/Maintainerr/Maintainerr)'s collections, on when `seerr.url` is set.

**The rules are fixed and opinionated.** They are one household's rules, built in, not a rule editor. The idea:

- **Watched it? It goes.** Once everyone who requested something in Seerr has watched it, it leaves.
- **Nobody watched it? It goes too, just later.** A movie qualifies after a month on the server, a season a few weeks after its last episode arrived.
- **There's a grace period.** Whatever qualifies is queued, and deleted only weeks later, with the days left on its Plex poster in the meantime.
- **Asked for it again? It stays.** Anything requested again after the last watch waits for the new request to be watched.
- **Nothing is deleted until you say so.** It starts in shadow mode: it only shows what would go, and why.

The day counts and the three optional user names below can be changed (also on `/settings`), and **Keep** takes any item out for good. Beyond that the rules don't bend. If you want rules of your own (by rating, genre, file size, disk space, labels…), [Maintainerr](https://github.com/Maintainerr/Maintainerr) does all of that and is the better tool for it.

**Trying it:** set `seerr.url`/`SEERR_API_KEY` (plus the Plex and Sonarr settings it shares), set `cleanup.delete` to `false` first (it's on by default) and open `/cleanup`. Each collection shows what it would delete and when; pointing at a poster shows every check, ✓ or ✗, and **Test media** explains any title in the library. Days-left posters are on by default, so queued items get "N DAYS LEFT" on their Plex poster; set `cleanup.days_left_posters: false` first if you'd rather Plex stayed untouched while you look. Once the collections hold what you expect, turn on *Delete when due* on `/settings` (or set `cleanup.delete` back to `true`).

**The two collections**, as the rules have it (`/cleanup` shows the same in plain words, per collection):

- **Movies** — it qualifies when
  - everyone who requested it has watched it, or `cleanup.shared_user` requested it and `cleanup.owner` watched it, or it has been on the server `cleanup.movie_age_days` (30);
  - **and** it was watched after the last request, or never watched, or is that old;
  - **or** `cleanup.always_user` requested it, whatever else.

  It is deleted `cleanup.movie_delay_days` (30) after qualifying, from Radarr with its files.
- **TV shows** (per season) — it qualifies when
  - it was last watched `cleanup.season_age_days` (15) ago, or never watched and its last episode came that long ago, or every requester (or the owner, for the shared user's requests) watched every episode, or nobody requested it and every episode is watched (a new season Sonarr fetched on its own goes this way);
  - **and** it was watched after the last request, never watched, or not requested;
  - **and** the season has finished airing;
  - **and** the show has ended or is still running (or `cleanup.always_user` requested it).

  It is deleted `cleanup.season_delay_days` (15) after qualifying: the season is unmonitored and its files deleted. A show that has ended (or that `cleanup.always_user` requested) then leaves Sonarr once no season is left; a show still running stays for its next season. (Maintainerr needs two collections for this, Ended and Continuing shows; seasons queued under the old two move here with their dates.)

The user names are optional: leave them out and those rules simply aren't there.

Once a day at `cleanup.time` (default 01:00; a run missed while controllarr was down happens a minute after start) controllarr reads Plex (items and the whole watch history), Seerr (every request) and Sonarr (status and airing). Matching items enter their collection with that date; items that stop matching leave (unless added by hand, or a value couldn't be read this run). If any source fails, the run stops and nothing changes. State lives in `/config/cleanup/state.json`.

**`/cleanup`** opens on one card per collection, side by side across the width: a fan of the posters leaving soonest (the next one in front), how many are queued, their size and the next leave date. A *Kept* card joins them once something is kept. The last run, the Maintainerr comparison, **Test media** and **Run now** sit on one quiet line at the bottom of the screen. A card opens the collection: big posters (the season's own art for seasons) in the order they leave, anything already due first under its own *Due* header. Each poster has its days left on it (and, for a season, whether its show has *Ended* or is *Running*, top-left), and the title, season, leave day and size under it; pointing at it (or tapping it) shows the title, the episode count, a **Keep** button, and what the rules saw (requests, who watched, Sonarr status) with every check, ✓ or ✗. **Test media** (`/cleanup?c=test`) lists every movie and show in two columns, filtered as you type; pick one to see, for the movie or each season, which checks hold and whether it is in a collection, joins one on the next run, or doesn't qualify. With deleting on, each movie and season card there has a **Delete** button too: after a confirm it deletes that title at once, queued or not, the way its collection would (a season of an ended show takes the show with it once nothing is left). A show's heading there has **Delete show**, for a show you're done with: after a confirm the whole show is deleted from Sonarr with all its files (so no new season comes either), marked *Deleted* in Seerr (requests kept) and rescanned out of Plex, with an ntfy message. It works whether or not *Delete when due* is on. Inside a collection, the closed panel at the top shows its rules in plain words (grouped as *Any of* / *And all of* / *Or*), then how long after qualifying an item is deleted, and **Add by hand**; **Keep** on a poster keeps an item out of every collection for good (undo it on the *Kept* card's page). With `cleanup.maintainerr_url` set, each collection is compared with Maintainerr's and any difference is listed under *Not like Maintainerr*.

**Deleting** is on by default (`cleanup.delete`, or *Delete when due* on `/settings`); with it off, Cleanup runs in shadow mode and items that are due only say so. When on, each run deletes what is due — at most 10, oldest first, the rest on the next run — the way Maintainerr handles the same collections: a movie is deleted from Radarr with its files; a season is unmonitored in Sonarr and its episode files deleted (for a show that has ended, the show goes too once nothing is left and Seerr has no other open request for it); then a movie, or a show with nothing left, is marked *Deleted* in Seerr (its trash bin badge; a single season gets it from Seerr's own availability sync), with its requests kept as Maintainerr left them — it can still be requested again — and Plex rescans the folder. Ten minutes after the last delete Plex is asked to clean bundles, so the deleted items' days-left posters go too (otherwise its weekly task does it). An item the rules no longer back that run waits (one added by hand goes anyway). If Radarr/Sonarr refuses, nothing else happens and the item stays queued. One ntfy message lists what each run deleted. **Delete** (bottom-right on a poster) deletes a queued item at once, after a confirm.

**New seasons wait for a request** on shows only other people asked for: after each run, a show in Sonarr whose Seerr requests are all from people not in `cleanup.new_seasons_for` (*New seasons by themselves for* on `/settings`; put yourself there) gets *Monitor new seasons: none*, and any later season Sonarr already picked up by itself (monitored, not requested, nothing downloaded) is unmonitored. They request each new season in Seerr, even before it airs. Shows someone on that list requested keep downloading new seasons on their own. A show with no request at all is left as Sonarr has it: set *Monitor New Seasons* to *None* there for one that isn't yours. Once someone on the list requests a season of another person's show it counts as theirs and goes back to *all*. Declined requests don't count. Needs Seerr; with the list empty, nothing is changed.

**Days-left posters:** everything queued gets "N DAYS LEFT" (or "LEAVING TODAY") written at the bottom of its poster in Plex, updated after every run and after a change on the page. The original is saved to `/config/cleanup/overlays` first and put back once the item leaves its collection or is kept, or when `cleanup.days_left_posters: false` (*Days-left posters* on `/settings`). **Purge posters** (under *Days-left posters* on `/settings`) puts every original back at once and turns Days-left posters off until you turn them on again. controllarr's own pages always show the original.

**Moving over from Maintainerr:** with `cleanup.maintainerr_url` set, every collection is compared with Maintainerr's, and an item both hold takes Maintainerr's date, so it leaves on the day Maintainerr said it would. Turn Maintainerr's own deleting and poster overlays off (Settings → Overlays → reset restores the original posters) before switching `cleanup.delete` on, then drop `cleanup.maintainerr_url`.

### qBittorrent — periodic maintenance
On a configurable interval, applies share limits and removes finished torrents that have exceeded a ratio or seed-time threshold (or whose tracker is unregistered). Torrents you tag `long` in qBittorrent seed for 90 days, and torrents you tag `short` for 60 hours, both with unlimited ratio (tags and limits configurable, `-1` meaning no limit).

`POST /qbit/tag` runs that maintenance right away: tags/limits, then removes torrents that hit their ratio/seed-time limit (or are unregistered).

### Settings
**`/settings`** changes, while running and without a restart, what is safe to change live, in the sidebar's order: Plex stop times, users, stop message and transcode alerts (when ntfy is set); the cleanup time, whether it deletes, day counts and user names; the qBittorrent interval, limits and tags; the Prowlarr default indexers and window; the links to the other apps (*Connections*: saved at once, used after a restart, each showing whether its API key is in the env); debug logging. Only parts that are set up are shown, each in its colour from `/logs`. A save writes [`/config/settings.json`](#settingsjson) back; a value off its default offers *Use it* to go back. Secrets stay in the env.

### Pages
`/calendar`, `/history`, `/cleanup`, `/logs` and `/settings` share one sidebar on wider screens; below 900px a bottom tab bar takes its place. Each page has its own colour (Calendar sky, History Plex yellow, Cleanup coral, Logs green, Settings red-coral). They are set in [Inter](https://rsms.me/inter/) (SIL OFL), bundled in the binary and served from `/fonts`, so no page loads anything from a font CDN. None of them has a login of its own: run Controllarr on your LAN, or behind the same reverse proxy / access control as your other arr services.

### Logging
Writes to `/config/controllarr.log` (plain text, ANSI stripped). Lines older than 30 days are trimmed nightly.

Everything controllarr keeps lives in that one mount:

```
/config/
  controllarr.log
  settings.json        the settings (links, names, rules); secrets stay in the env
  cleanup/             state.json, last-run.json, overlays.json, overlays/ (original posters)
  history/             plays.jsonl, posters/
```
The log is also viewable in the browser at **`/logs`** — colour-coded per subsystem, newest first,
auto-refreshing every 20s, with a search box that filters as you type (`?q=`); `?n=` sets how many
trailing lines to show (default 2000).

The log keeps to what happened: a delete, a torrent removed, a stream stopped, an upgrade, an error. `debug: true` (or *Debug logging* on `/settings`) adds the steps in between and the runs where nothing happened, which is meant for working out a problem rather than for every day.

---

## docker-compose.yml

The env holds only the timezone and the secrets; everything else is in [`settings.json`](#settingsjson).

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
      # only the parts you use
      - PROWLARR_API_KEY=your-prowlarr-api-key
      - SONARR_API_KEY=your-sonarr-api-key
      - RADARR_API_KEY=your-radarr-api-key
      - SEERR_API_KEY=your-seerr-api-key
      - PLEX_TOKEN=your-plex-token
      - QBIT_API_KEY=your-qbit-api-key
    volumes:
      - ./config:/config
```

| Variable | Description |
|---|---|
| `TZ` | Timezone for Plex stop times, the cleanup time and calendar days (e.g. `Europe/London`) |
| `PROWLARR_API_KEY` | Prowlarr → Settings → General. Needed with `prowlarr.url` |
| `SONARR_API_KEY` | Sonarr → Settings → General. Needed with `sonarr.url` |
| `RADARR_API_KEY` | Radarr → Settings → General. Needed with `radarr.url` |
| `SEERR_API_KEY` | Seerr → Settings → General. Needed with `seerr.url` |
| `PLEX_TOKEN` | The server owner's token (so the watch history covers every user). Needed with `plex.url` |
| `QBIT_API_KEY` | qBittorrent Web UI API key |

A link set in `settings.json` without its key is logged (and sent to ntfy) and that part stays off; the rest starts as usual.

---

## settings.json

`/config/settings.json`. On the first start controllarr writes it with the defaults below: every link and name empty, and a part with no link is off. Fill in what you use and restart. A setting the file leaves out keeps its default, and the file is written back in full (tidied), so a setting added in a new version shows up in it. Nothing in it stops the start: a key controllarr doesn't know (misspelt?) is logged, a bad value is logged and uses its default, a file that isn't valid JSON is logged and all the defaults are used, and in each case the file is left as it is so you can fix it.

Everything below except `plex.history` can also be changed on [`/settings`](#settings), which writes the file back. A changed link counts after a restart; the rest at once.

```json
{
  "sonarr":   { "url": "http://sonarr:8989", "public_url": "https://sonarr.example.com" },
  "radarr":   { "url": "http://radarr:7878", "public_url": "https://radarr.example.com" },
  "prowlarr": { "url": "http://prowlarr:9696", "indexers_always_on": ["indexer1"], "all_on_minutes": 5 },
  "seerr":    { "url": "http://seerr:5055", "episode_emails": [] },
  "plex": {
    "url": "http://plex:32400",
    "stop_times": ["00:00", "01:00"],
    "stop_users": ["user1", "user2"],
    "stop_message": "Session stopped by an automatic task. Resume playback if you're not asleep.",
    "transcode_alerts": true,
    "history": true
  },
  "cleanup": {
    "time": "01:00",
    "delete": true,
    "days_left_posters": true,
    "movie_age_days": 30,
    "movie_delay_days": 30,
    "season_age_days": 15,
    "season_delay_days": 15,
    "owner": "owner-plex-username",
    "shared_user": "shared-seerr-username",
    "always_user": "seerr-username",
    "new_seasons_for": [],
    "maintainerr_url": ""
  },
  "qbittorrent": {
    "url": "http://qbittorrent:8080",
    "interval_hours": 4,
    "untagged": { "seed_days": 30, "ratio": 1.5 },
    "long":     { "tag": "long", "seed_days": 90, "ratio": -1 },
    "short":    { "tag": "short", "seed_hours": 60, "ratio": 1 }
  },
  "ntfy":  { "url": "https://ntfy.example.com/your-topic" },
  "debug": false
}
```

### Links (a changed one counts after a restart)
| Setting | Description |
|---|---|
| `sonarr.url`, `radarr.url` | e.g. `http://sonarr:8989`. Each turns on its half of `/calendar`; Sonarr is also needed by Cleanup, Radarr for deleting movies |
| `sonarr.public_url`, `radarr.public_url` | The browser's link for calendar titles, when it isn't `url`. Empty: `url` |
| `prowlarr.url` | Turns on the on-demand indexer enable |
| `seerr.url` | Turns on Cleanup (also needs Plex and Sonarr) |
| `plex.url` | Turns on stream stops, transcode alerts and `/history` |
| `qbittorrent.url` | Turns on the torrent maintenance |
| `ntfy.url` | Full topic URL. Radarr/Sonarr upgrade notifications, transcode alerts, cleanup summaries and every logged error |
| `cleanup.maintainerr_url` | Moving over from Maintainerr: compare with its collections and take its dates (no API key needed) |
| `plex.history` | `/history` and the plays it keeps in `/config/history/plays.jsonl`; default `true` |

### Prowlarr
| Setting | Default | Description |
|---|---|---|
| `prowlarr.indexers_always_on` | `[]` | Indexers kept on between searches; at least one, or Prowlarr stays off |
| `prowlarr.all_on_minutes` | `5` | How long every indexer stays on after a trigger |

### Plex
| Setting | Default | Description |
|---|---|---|
| `plex.stop_times` | `["00:00", "01:00"]` | When streams of the users below are stopped. Empty: never |
| `plex.stop_users` | `[]` | Plex users whose streams are stopped. Empty: nobody |
| `plex.stop_message` | *Session stopped by an automatic task…* | What the player shows |
| `plex.transcode_alerts` | `true` | A ntfy message when any stream starts transcoding video (needs `ntfy.url`) |

### Cleanup
| Setting | Default | Description |
|---|---|---|
| `cleanup.time` | `"01:00"` | When the rules run each day |
| `cleanup.delete` | `true` | Deletes what is due; needs `radarr.url`, or Cleanup stays off. `false` is shadow mode |
| `cleanup.days_left_posters` | `true` | Writes the days left on the Plex poster of everything queued; `false` puts the originals back |
| `cleanup.movie_age_days` | `30` | A movie qualifies after this long on the server |
| `cleanup.movie_delay_days` | `30` | Days a movie stays queued before it is due |
| `cleanup.season_age_days` | `15` | A season qualifies this long after its last watch, or after its last episode came if nobody watched it |
| `cleanup.season_delay_days` | `15` | Days a season stays queued before it is due |
| `cleanup.owner` | `""` | Plex username the shared user watches on |
| `cleanup.shared_user` | `""` | Seerr user without a Plex account of their own: their requests count as watched once the owner has watched them |
| `cleanup.new_seasons_for` | `[]` | Seerr users whose requested shows get new seasons by themselves; anyone else's wait for a request. Empty: off |
| `cleanup.always_user` | `""` | Seerr/Plex user whose requests leave on schedule, watched or not (their running shows are handled as ended) |

The names are optional; without them those rules are simply left out.

### Seerr
| Setting | Default | Description |
|---|---|---|
| `seerr.episode_emails` | `[]` | Seerr users who get [new-episode emails](#seerr--sonarr--new-episode-emails) for shows they requested (Plex username, else Seerr username or display name). Empty: off. On `/settings` it's a picker in the Seerr card, shown once Seerr and Sonarr are set: it lists Seerr's users and says which of them Seerr wouldn't email |

### qBittorrent
| Setting | Default | Description |
|---|---|---|
| `qbittorrent.interval_hours` | `4` | How often maintenance runs |
| `qbittorrent.untagged.seed_days` | `30` | Remove torrents seeded longer than this |
| `qbittorrent.untagged.ratio` | `1.5` | Remove torrents that hit this ratio |
| `qbittorrent.long.tag` | `"long"` | Torrents with this tag get the long limits instead (applied in qBittorrent and used for removal). Unregistered torrents are still cleaned up |
| `qbittorrent.long.seed_days` | `90` | `-1` = no limit |
| `qbittorrent.long.ratio` | `-1` | `-1` = no limit |
| `qbittorrent.short.tag` | `"short"` | Torrents with this tag get the short limits, for ones you only want to seed briefly. Wins over the long tag |
| `qbittorrent.short.seed_hours` | `60` | `-1` = no limit |
| `qbittorrent.short.ratio` | `1` | `-1` = no limit |

### General
| Setting | Default | Description |
|---|---|---|
| `debug` | `false` | Log every step, not just what changed: qBit runs and Plex stop times with nothing to do, each step of a cleanup delete, how many days-left posters changed, what was read and what's queued after each cleanup run, calendar fetches, webhooks that aren't upgrades, and every request that isn't a page view |

### Radarr / Sonarr webhooks

**Radarr:** Settings → Connect → Add → Webhook
- URL: `http://controllarr:5678/radarr-webhook` (use the Docker service name if in the same stack)
- Method: POST
- Triggers: check **On File Import** and **On File Upgrade** (both required by Radarr)

**Sonarr:** Settings → Connect → Add → Webhook
- URL: `http://controllarr:5678/sonarr-webhook`
- Method: POST
- Triggers: check **On File Import** and **On File Upgrade** (both required by Sonarr)

Upgrades are filtered server-side — only `isUpgrade: true` events send an ntfy push.

---

## Upgrading from 2.0

2.1 moves the settings out of the env and into [`settings.json`](#settingsjson), and the mount from `/logs` to `/config`. Nothing is carried over by itself:

1. **The mount:** `./logs:/logs` becomes `./config:/config`. Move the files into their new places (the left side is the old `./logs`):

   | 2.0 | 2.1 |
   |---|---|
   | `controllarr.log` | `controllarr.log` |
   | `plex-history.jsonl` | `history/plays.jsonl` |
   | `posters/` | `history/posters/` |
   | `cleanup.json` | `cleanup/state.json` |
   | `cleanup-last-run.json` | `cleanup/last-run.json` |
   | `overlays.json`, `overlays/` | `cleanup/overlays.json`, `cleanup/overlays/` |
   | `settings.json` | delete it: the old format (env var names) isn't read |

2. **The env:** keep `TZ` and the API keys/token. Every other variable is ignored now: start once, and controllarr writes `/config/settings.json` with the defaults; put your URLs, names and values in it and restart. Most map one to one (`SONARR_URL` → `sonarr.url`, `CLEANUP_DELETE` → `cleanup.delete`, `PROWLARR_DEFAULT_INDEXERS` → `prowlarr.indexers_always_on`…).
3. **Cleanup:** it runs once a day at `cleanup.time` (01:00) instead of every `CLEANUP_INTERVAL_HOURS`, and `CLEANUP_WATCHED_DAYS` + `CLEANUP_UNWATCHED_DAYS` became one `cleanup.season_age_days` (15).

---

<p align="center">
  <sub>Fully vibecoded</sub>
</p>
