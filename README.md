# controllarr

Personal home-lab service that ties together Prowlarr, Plex, and qBittorrent into one container.

---

## What it does

### Prowlarr — on-demand indexer enable
Listens on TCP port **5678**. Any connection to that port enables all Prowlarr indexers for a configurable window (default 5 min), then restores only the default indexers. Reconnecting while the window is active resets the timer.

### Plex — scheduled session kills
At configured times (e.g. midnight, 1am), kills active Plex sessions for specific users. Sends a message before terminating so they know it wasn't a crash.

### qBittorrent — periodic maintenance
On a configurable interval, applies share limits, tags torrents, and removes finished ones that have exceeded a ratio or seed-time threshold (or whose tracker is unregistered).

### Logging
Writes to `/logs/controllarr.log` (plain text, ANSI stripped). Lines older than 30 days are trimmed nightly.

---

## Environment variables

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

### qBittorrent (optional)
| Variable | Default | Description |
|---|---|---|
| `QBIT_URL` | — | e.g. `http://192.168.1.10:8080` |
| `QBIT_API_KEY` | — | qBittorrent Web UI API key |
| `QBIT_INTERVAL_HOURS` | `4` | How often to run maintenance |
| `QBIT_MAX_SEED_DAYS` | `30` | Remove torrents seeded longer than this |
| `QBIT_MAX_RATIO` | `1.5` | Remove torrents that hit this ratio |

### Radarr upgrade notifications (optional)
| Variable | Description |
|---|---|
| `NTFY_URL` | Full ntfy topic URL, e.g. `https://ntfy.example.com/my-topic` |

In Radarr: **Settings → Connect → Add → Webhook**, set the URL to `http://<controllarr-host>:5678/radarr-webhook` and enable **On Download**. Upgrades are filtered server-side — fresh downloads are silently ignored, only upgrades trigger a push.

### Other
| Variable | Description |
|---|---|
| `TZ` | Timezone for Plex stop times (e.g. `Europe/London`) |
