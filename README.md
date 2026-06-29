# controllarr

Personal home-lab service that ties together Prowlarr, Radarr, Plex, and qBittorrent into one container.

---

## What it does

### Prowlarr — on-demand indexer enable
Listens on port **5678**. A GET to `/enable-prowlarr` enables all Prowlarr indexers for a configurable window (default 5 min), then restores only the default indexers. Hitting the endpoint while the window is active resets the timer.

### Radarr — upgrade notifications via ntfy
Receives Radarr webhook events at `POST /radarr-webhook`. Radarr requires both "On File Import" and "On File Upgrade" to be checked, so filtering is done server-side: only upgrades (`isUpgrade: true`) trigger an ntfy push. Fresh downloads are silently ignored.

### Plex — scheduled session kills
At configured times (e.g. midnight, 1am), kills active Plex sessions for specific users. Sends a message before terminating so they know it wasn't a crash.

### qBittorrent — periodic maintenance
On a configurable interval, applies share limits, tags torrents, and removes finished ones that have exceeded a ratio or seed-time threshold (or whose tracker is unregistered).

### Logging
Writes to `/logs/controllarr.log` (plain text, ANSI stripped). Lines older than 30 days are trimmed nightly.

---

## docker-compose.yml

```yaml
services:
  controllarr:
    image: ghcr.io/daviddanko/controllarr:latest
    container_name: controllarr
    restart: unless-stopped
    ports:
      - "5678:5678"
    environment:
      - TZ=${TZ:-Europe/London}

      # Prowlarr (required)
      - PROWLARR_URL=${PROWLARR_URL:-http://prowlarr:9696}
      - PROWLARR_API_KEY=${PROWLARR_API_KEY:-}
      - PROWLARR_DEFAULT_INDEXERS=${PROWLARR_DEFAULT_INDEXERS:-indexer1,indexer2}
      - PROWLARR_ENABLE_DURATION_SECONDS=${PROWLARR_ENABLE_DURATION_SECONDS:-300}

      # Radarr — upgrade notifications via ntfy (optional)
      - NTFY_URL=${NTFY_URL:-}

      # Plex — scheduled session kills (optional, all or nothing)
      - PLEX_URL=${PLEX_URL:-}
      - PLEX_TOKEN=${PLEX_TOKEN:-}
      - PLEX_STOP_TIMES=${PLEX_STOP_TIMES:-23:00}
      - PLEX_STOP_USERS=${PLEX_STOP_USERS:-}

      # qBittorrent — periodic maintenance (optional)
      - QBIT_URL=${QBIT_URL:-}
      - QBIT_API_KEY=${QBIT_API_KEY:-}
      - QBIT_INTERVAL_HOURS=${QBIT_INTERVAL_HOURS:-4}
      - QBIT_MAX_SEED_DAYS=${QBIT_MAX_SEED_DAYS:-30}
      - QBIT_MAX_RATIO=${QBIT_MAX_RATIO:-1.5}
    volumes:
      - ./logs:/logs
```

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

### Radarr (optional)
| Variable | Description |
|---|---|
| `NTFY_URL` | Full ntfy topic URL, e.g. `https://ntfy.example.com/my-topic` |

**Radarr setup:** Settings → Connect → Add → Webhook
- URL: `http://controllarr:5678/radarr-webhook` (use the Docker service name if in the same stack)
- Method: POST
- Triggers: check **On File Import** and **On File Upgrade** (both required by Radarr)

Upgrades are filtered server-side — only `isUpgrade: true` events send an ntfy push.

### Other
| Variable | Description |
|---|---|
| `TZ` | Timezone for Plex stop times (e.g. `Europe/London`) |
