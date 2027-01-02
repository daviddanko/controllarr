<p align="center">
  <img src="cmd/controllarr/assets/mark.png" width="140" alt="Controllarr Logo" />
</p>

<h1 align="center">Controllarr<br><br></h1>

<p align="center">
  <strong>One container that runs the chores across your homelab media stack.</strong>
</p>

<p align="center">
  Controllarr ties Prowlarr, Sonarr, Radarr, Plex, Seerr and qBittorrent together, takes the place of qbit_manage, Maintainerr and Plex-Auto-Languages, and handles the recurring jobs between them — on-demand indexer windows, upgrade and transcode notifications, scheduled Plex session kills, qbit_manage-style torrent maintenance, an upcoming-releases calendar, a Plex watch history, remembered audio and subtitle choices, and Maintainerr-style cleanup collections — with a settings page to change it all while it runs.
</p>

---

## What it does

### Prowlarr — indexers on demand
`GET /enable-prowlarr` turns on every Prowlarr indexer for a few minutes (default 5), then leaves only your always-on ones. Calling it again resets the timer.

### Radarr / Sonarr — upgrade notifications
Webhooks at `/radarr-webhook` and `/sonarr-webhook`. Upgrades can send an ntfy push; fresh downloads don't.

### Seerr — new-episode emails
Seerr emails a requester only when their season first arrives. For the users in `seerr.episode_emails`, controllarr emails each new episode of shows they requested, sent as Seerr (its sender and SMTP settings) and respecting their *Request Available* notification setting. Imports are batched 10 minutes into one email; failures retry every 30 minutes. Needs Seerr, Sonarr and the Sonarr webhook.

**Also interested:** Seerr only tells the requester. Click the bell on a title's card in the calendar, tick other Seerr users, and they're emailed too: when the movie arrives, or for every new episode of the show. Movies need the Radarr webhook. Cleanup doesn't wait for them.

**Weekly reminders:** users in `seerr.reminder_emails` are emailed when something they requested is still not started a week after it was downloaded (at the next midday), and weekly after that; for movies only in weeks 1, 2 and 4. Three days before Cleanup deletes it, a last email says until when it's there. Titles kept in Cleanup get none. New episodes count once they were up to date with the show; anything else they started is in their Continue Watching, so it's left out. Titles they're ticked for as *Also interested* count too, but only what arrived after the tick. An envelope on the calendar marks the days reminders go out, with a green SENT once they have. Needs Seerr and Plex.

**Transcode emails:** users in `seerr.transcode_emails` are emailed when their own stream starts transcoding video, and again when it no longer does. Works with or without ntfy. Needs Seerr and Plex.

### Calendar
`/calendar` (also `/`): a month-style grid of upcoming Sonarr episodes and Radarr digital releases, with posters, premiere/finale colours and a ✓ for what's already downloaded. Point at a title (or tap it) for its plot, scores, cast and languages; a show's cast and Rotten Tomatoes score need Seerr. A bin marks the days Cleanup deletes something, with a red DELETED once it has. Becomes a day list on phones. Works with either app or both.

### Plex — session kills and transcode alerts
At set times, stops streams for chosen users with a message explaining why. `GET /plex/sessions` lists streams and `POST /plex/stop?session=<id>` stops one. An ntfy push, or an email to whoever is watching, can go out when a stream starts or stops transcoding video.

### Plex — remembered audio and subtitles
Replaces [Plex-Auto-Languages](https://github.com/JourneyDocker/Plex-Auto-Languages). Change the audio or subtitles while watching an episode, and the show's later episodes (new ones too) get the same, separately for each Plex user. Only your own change counts: an episode without that track gets the closest one, and yours once it's there. A choice is picked up near the end of the episode or when you stop it. Off by default: turn on `plex.remember_tracks`, and stop Plex-Auto-Languages first.

### Plex — watch history
A lightweight Tautulli replacement. Each finished stream is appended to `/config/history/plays.jsonl`; `/history` shows what's playing now and every play by day, with posters, progress, stream type and filters. `?format=json` returns the raw records.

### Cleanup — replaces Maintainerr
Two fixed collections, movies and TV seasons, with one household's rules built in rather than a rule editor (if you want your own rules, use [Maintainerr](https://github.com/Maintainerr/Maintainerr)):

- **Watched by the requester?** It goes.
- **Nobody watched it?** It goes later: movies after 30 days on the server, seasons 15 days after their last episode.
- **Requested again since the last watch?** It stays.
- **Grace period:** qualifying items are queued 30 days (movies) or 15 days (seasons), with "N DAYS LEFT" on their Plex poster.

It runs daily at `cleanup.time`. Deleting removes movies from Radarr, and season files from Sonarr (and usually the show with its last season, see below), marks them deleted in Seerr and rescans Plex. At most 10 a run.

`/cleanup` shows each collection and what goes when. Hover a poster for every rule check, **Keep** it for good, or delete it now. **Test media** explains any title in the library.

**Try it first:** set `cleanup.delete: false` (shadow mode: nothing is deleted) and look at `/cleanup` before turning on *Delete when due*.

**New seasons on request:** list the users who follow shows to the end in `cleanup.new_seasons_for` (*Automatic new seasons* under Seerr on `/settings`). Shows they requested stay in Sonarr, and each new season is requested in Seerr in their name, so Cleanup treats it like any season they requested (even when Seerr refuses the request because Sonarr already monitors the season). A show nobody requested (added in Sonarr by hand) counts as the first listed user's. To stop following a show, delete or unmonitor it in Sonarr. Everyone else requests each season in Seerr: once the last season on disk is deleted, the show leaves Sonarr, even if it's still running, and a new request adds it back. With nobody listed, every emptied show leaves, and Sonarr's own new-season settings are left alone.

### Taste — will I like it?
Needs Radarr for movies and Sonarr for shows. `/taste` learns from your own IMDb ratings and gives the chance that you'd give a movie or show a 7 or more. Upload your IMDb ratings export on `/settings` to turn it on. Sign in to [MovieLens](https://movielens.org) there too (after importing the same export on its site) to see the rating it expects from you too (movies only). Titles in the calendar show the answer on their card.

### qBittorrent — replaces qbit_manage
Every few hours, applies share limits and removes torrents past their ratio or seed time, or that their tracker calls unregistered on two runs in a row (with no other tracker still working). Tag a torrent `long` (90 days) or `short` (60 hours) for other limits. `POST /qbit/tag` runs it now. (If you want more than that, use [qbit_manage](https://github.com/StuffAnThings/qbit_manage).)

### Notifications — ntfy
Set `ntfy.url`, then pick what you get under **Notifications** on `/settings`: movie upgrades, episode upgrades, transcodes and errors (on by default), what Cleanup added or deleted (off by default). Errors include Prowlarr, Plex or qBittorrent being down for a few minutes, and coming back.

### Settings, pages and logs
`/settings` changes nearly everything live and writes it back to `settings.json`; secrets stay in the env. `/calendar`, `/history`, `/cleanup`, `/taste`, `/logs` and `/settings` share a sidebar (a tab bar on phones). There's no login, so keep it on your LAN or behind your reverse proxy.

Everything lives in `/config`: `controllarr.log` (30 days, also at `/logs`), `settings.json`, `interested.json`, `episode-emails.json`, `tracks.json`, `cleanup/`, `history/` and `taste/`.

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
      # only the parts you use
      - PROWLARR_API_KEY=your-prowlarr-api-key
      - SONARR_API_KEY=your-sonarr-api-key
      - RADARR_API_KEY=your-radarr-api-key
      - SEERR_API_KEY=your-seerr-api-key
      - PLEX_TOKEN=your-plex-token   # the server owner's, so history covers every user
      - QBIT_API_KEY=your-qbit-api-key
    volumes:
      - ./config:/config
```

---

## settings.json

On first start controllarr writes `/config/settings.json` with these defaults. Fill in the URLs you use and restart; a part without a URL (or its API key) stays off. A bad value is logged and its default is used.

```json
{
  "calendar": { "reminder_icons": true, "cleanup_icons": true },
  "sonarr":   { "url": "http://sonarr:8989", "public_url": "https://sonarr.example.com" },
  "radarr":   { "url": "http://radarr:7878", "public_url": "https://radarr.example.com" },
  "prowlarr": { "url": "http://prowlarr:9696", "indexers_always_on": ["indexer1"], "all_on_minutes": 5 },
  "seerr":    { "url": "http://seerr:5055", "episode_emails": [], "reminder_emails": [], "transcode_emails": [] },
  "plex": {
    "url": "http://plex:32400",
    "stop_times": ["00:00", "01:00"],
    "stop_users": ["user1", "user2"],
    "stop_message": "Session stopped by an automatic task. Resume playback if you're not asleep.",
    "transcode_alerts": true,
    "history": true,
    "remember_tracks": false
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
    "new_seasons_for": []
  },
  "qbittorrent": {
    "url": "http://qbittorrent:8080",
    "interval_hours": 4,
    "untagged": { "seed_days": 30, "ratio": 1.5 },
    "long":     { "tag": "long", "seed_days": 90, "ratio": -1 },
    "short":    { "tag": "short", "seed_hours": 60, "ratio": 1 }
  },
  "ntfy": {
    "url": "https://ntfy.example.com/your-topic",
    "movie_upgrades": true,
    "episode_upgrades": true,
    "cleanup_queued": false,
    "cleanup_deleted": false,
    "errors": true
  },
  "debug": false
}
```


| Setting | Description |
|---|---|
| `*.url` | Turns that part on. Cleanup needs Seerr, Plex, Sonarr and Radarr |
| `sonarr.public_url`, `radarr.public_url` | Link for calendar titles, if different from `url` |
| `calendar.*_icons` | The envelope (reminders) and bin (Cleanup) next to a date |
| `prowlarr.indexers_always_on` | Indexers kept on between searches |
| `seerr.episode_emails` | Users who get new-episode emails |
| `seerr.reminder_emails` | Users who get weekly reminders |
| `seerr.transcode_emails` | Users told when their stream transcodes |
| `plex.stop_times`, `plex.stop_users` | When, and whose, streams are stopped |
| `plex.remember_tracks` | Later episodes get the audio and subtitles you pick |
| `cleanup.delete` | `false` = shadow mode |
| `cleanup.*_age_days`, `cleanup.*_delay_days` | When items qualify, and how long they stay queued |
| `cleanup.owner`, `cleanup.shared_user` | A Seerr user who watches on the owner's Plex profile: their requests count as watched once the owner watched them |
| `cleanup.new_seasons_for` | Users whose shows stay in Sonarr and get new seasons by themselves; others request each one |
| `qbittorrent.*` | Limits per tag; `-1` = no limit. `short` wins over `long` |
| `ntfy.url` | Full topic URL for every push |
| `ntfy.*`, `plex.transcode_alerts` | Which pushes are sent; `errors` covers every logged error and restored connections |
| `debug` | Log every step, not just changes |

### Radarr / Sonarr webhooks
Settings → Connect → Webhook, method POST, URL `http://controllarr:5678/radarr-webhook` (or `/sonarr-webhook`), with **On File Import** and **On File Upgrade** ticked.

---

<p align="center">
  <sub>Fully vibecoded</sub>
</p>
