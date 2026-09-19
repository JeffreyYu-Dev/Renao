# Renao

A Dropbox clone — a file sync engine written in Go, with a desktop app on top.

Point it at a folder and it keeps that folder in sync: it watches for changes,
splits changed files into content-defined chunks, and only ships the chunks
that actually differ instead of re-uploading whole files.

> **Status: work in progress.** The file watcher and the chunker are working.
> The transfer layer, the server, and the desktop UI are still being built —
> see [Project status](#project-status) for what's done and what isn't.

---

## How it works

```
  SYNC_FOLDER/                      the folder you're syncing
       │
       │  file created / written / renamed / removed
       ▼
  ┌──────────────┐
  │   watcher    │   native OS file events (FSEvents on macOS)
  └──────────────┘   normalized into one cross-platform Event type
       │
       ▼
  ┌──────────────┐
  │   chunker    │   FastCDC — content-defined chunk boundaries, so an
  └──────────────┘   edit in the middle of a file doesn't shift every
       │             chunk after it
       ▼
  ┌──────────────┐
  │    index     │   SQLite (GORM) — which chunks make up which file,
  └──────────────┘   and which ones the server already has
       │
       ▼
  ┌──────────────┐
  │   transfer   │   upload only the chunks the server is missing
  └──────────────┘
       │
       ▼
     server
```

### Why content-defined chunking

The naive approach is to cut a file into fixed 4MB blocks. The problem is
insertion: add one byte at the front of a file and every block boundary after
it shifts, so every block hashes differently and the whole file gets
re-uploaded.

FastCDC picks boundaries based on a rolling hash of the *content* rather than
on byte offsets. Insert a byte and only the chunk containing it changes — the
chunks on either side keep their boundaries and their hashes, so they don't get
re-sent. That's what makes syncing a small edit to a large file cheap.

The implementation in `internal/chunker` is a lightly modified port of
[jotfs/fastcdc-go](https://github.com/jotfs/fastcdc-go).

### Why a per-platform watcher

Each OS exposes filesystem changes differently, and the differences leak: macOS
FSEvents reports coalesced batches and can tell you it dropped events under
load, while other platforms need every subdirectory registered by hand.

`internal/watch` hides that behind one `Watcher` interface and one `Event`
type, with a separate implementation per platform selected by build tag
(`watcher_darwin.go`, `watcher_linux.go`, `watcher_windows.go`). Everything
downstream sees the same four operations — `CREATE`, `WRITE`, `REMOVE`,
`RENAME` — no matter where it's running.

---

## Layout

```
renao/
├── client/
│   ├── sync/                  the sync engine (Go)
│   │   └── internal/
│   │       ├── chunker/       FastCDC content-defined chunking
│   │       ├── watch/         per-platform filesystem watcher
│   │       ├── store/         SQLite chunk/file index (GORM)
│   │       ├── transfer/      chunk upload / download
│   │       ├── hash/          chunk fingerprinting
│   │       ├── config/        environment loading
│   │       └── cmd/renao/     CLI entrypoint
│   └── UI/                    desktop app (Wails v3 + web frontend)
├── server/                    sync server (Go)
│   └── internal/
│       ├── api/
│       ├── auth/
│       ├── sync/
│       └── cron-jobs/
└── SYNC_FOLDER/               the watched folder
```

---

## Running it

You'll need **Go 1.27+**. For the desktop app you'll also need the
[Wails v3 CLI](https://v3alpha.wails.io/).

### The watcher

```bash
cd client/sync

# watch the default folder (SYNC_FOLDER/)
go run ./internal/cmd/renao

# or point it somewhere else
go run ./internal/cmd/renao -dir /path/to/folder
```

Create, edit, or delete a file in the watched folder and the events print to
stdout:

```
2026/09/19 16:04:11 watching /path/to/SYNC_FOLDER for changes (ctrl-c to stop)
2026/09/19 16:04:18 CREATE file /path/to/SYNC_FOLDER/notes.txt
2026/09/19 16:04:22 WRITE file /path/to/SYNC_FOLDER/notes.txt
```

Ctrl-C to stop.

### The desktop app

```bash
cd client/UI
wails3 dev      # development, with hot reload
wails3 build    # production binary
```

### Configuration

The sync engine reads a `.env` file from its working directory:

```bash
# client/sync/.env
DATABASE_NAME=renao.db
```

---

## Project status

| Piece | State |
|---|---|
| Filesystem watcher (macOS) | Working — FSEvents, recursive, with drop detection |
| Filesystem watcher (Linux / Windows) | Stubbed behind the same interface |
| FastCDC chunker | Working |
| SQLite index | Connection and migration wiring in place |
| Chunk hashing | Not started |
| Upload / download | Not started |
| Server (auth, API, sync) | Scaffolded — auth is the next piece, via Google / GitHub OAuth |
| Desktop UI | Wails scaffold, not yet wired to the engine |
