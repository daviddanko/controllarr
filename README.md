# Controllarr

A tiny Go service that **enables every indexer in your Prowlarr instance for a configurable window** (default: 5 minutes) the moment any TCP connection is opened on port **5678**. When the timer expires, only your named default indexers are left enabled — everything else is disabled again.

---

## How it works

```
TCP connection on port 5678
        │
        ▼
Enable ALL Prowlarr indexers via /api/v1/indexer
        │
        ▼
Timer starts (ENABLE_DURATION_SECONDS, default 300s)
        │
        ▼
Timer fires → disable all, re-enable only DEFAULT_INDEXER_NAMES
```

Connecting again while the window is active **resets the timer** rather than running a second enable cycle.

---

## Quick start

### 1. Clone & configure

```bash
git clone https://github.com/yourname/controllarr.git
cd controllarr
cp .env.example .env
$EDITOR .env   # fill in PROWLARR_URL, PROWLARR_API_KEY, DEFAULT_INDEXER_NAMES
```

### 2. Run

```bash
docker compose up -d
```

### 3. Trigger it

Open (and immediately close) a TCP connection to port 5678:

```bash
nc -z your-host 5678
```

That's it. All indexers are now enabled for the configured duration.

---

## Environment variables

| Variable | Required | Default | Description |
|---|---|---|---|
| `PROWLARR_URL` | ✅ | — | Base URL of Prowlarr, e.g. `http://192.168.1.10:9696` |
| `PROWLARR_API_KEY` | ✅ | — | Prowlarr API key (Settings → General) |
| `DEFAULT_INDEXER_NAMES` | ✅ | — | Comma-separated indexer names to keep enabled at idle, e.g. `MyIndexer` or `One,Two` |
| `ENABLE_DURATION_SECONDS` | ❌ | `300` | Seconds to keep all indexers enabled after a trigger |

Names in `DEFAULT_INDEXER_NAMES` are matched **case-insensitively**. A warning is logged at restore time for any name that doesn't match an indexer in Prowlarr.

The trigger port is fixed at **5678** and is not configurable.

---

## Building manually

```bash
go build -o controllarr .
./controllarr
```

Or with Docker:

```bash
docker build -t controllarr .
docker run --env-file .env -p 5678:5678 controllarr
```

---

## License

MIT
