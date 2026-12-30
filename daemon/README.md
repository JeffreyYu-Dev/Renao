# Daemon

Watches and syncs folders in the background. That's its core. Everything else,
such as signing in, is a feature beside it. The app and the `renao` command
control it over a local socket, like Docker's app and command control its engine.

It runs on macOS and Linux.

## Run it

    go run ./cmd/daemon         # until you stop it
    go run ./cmd/renao login    # in another terminal: login, logout or status

Signing in needs the server. See `../server/README.md`.

| Setting             | What it is        | If not set                 |
| ------------------- | ----------------- | -------------------------- |
| `RENAO_SERVER_URL`  | The server        | `http://localhost:8080`    |
| `RENAO_SYNC_FOLDER` | A folder to sync until some are chosen in the app | Nothing |
| `RENAO_SOCKET`      | The local socket  | See `internal/socket`      |

The chosen folders are in the database. To see the steps after a first sign-in again,
stop the daemon and delete `renao.db`, `renao.db-wal` and `renao.db-shm`. See
[The database](#the-database).

## Test it

    go vet ./... && go test -race ./...

## Parts

    app ────────┐
                ├─ gRPC, local socket ─→ daemon ─┬─ api
    renao login ┘                                ├─ session ─→ server
                                                 ├─ folders
                                                 └─ syncengine (the core)

| Part                     | What it does                                            |
| ------------------------ | ------------------------------------------------------- |
| `../api`                 | The contract between the daemon and everyone else       |
| `cmd/daemon`             | Starts the parts and connects them                      |
| `cmd/renao`              | The command line. It only uses the API                  |
| `internal/syncengine`    | Watches one folder. `cmd/daemon` runs one for each      |
| `internal/folders`       | Which folders sync on this computer                     |
| `internal/database`      | Opens the SQLite database and updates its tables        |
| `internal/session`       | Who's signed in, their name and picture, the tokens and the keychain |
| `internal/api`           | Translates between the contract and the features        |
| `internal/api/daemonv1`  | Made from the contract. Don't edit it                   |
| `internal/socket`        | Where the socket is, and opening it                     |
| `../client/src/daemon.rs`| The app's only way to the daemon                        |

Rules that keep each part easy to replace:

- The core doesn't import features, and features don't import each other. Only
  `cmd/daemon` connects them.
- Only `internal/api`, `cmd/renao` and `daemon.rs` know about gRPC.
- `internal/api` says what it needs from a feature in a small interface.
- When the core needs the server, give it something with
  `AccessToken(ctx) (string, error)`. `session.Account` has that. There must be only
  one `Account`, because each refresh replaces the token.
- A feature that fails is logged, and syncing goes on.
- Tokens never go through the API or into the log.
- Send facts through the API, such as bytes and times. Whoever shows them picks the
  words.
- Push changes in a stream. Don't poll.
- Give a feature its own process only if it's heavy or likely to crash, such as
  indexing files. The daemon starts it, and the app still talks only to the daemon.

## The database

The daemon keeps what it has to remember in SQLite, in `renao.db` beside the socket on
a Mac and in `~/.config/renao` on Linux. Only the daemon opens it. The app asks the
daemon.

To change the tables, add the next numbered file to `internal/database/migrations`.
It runs when the daemon starts. Never change, remove or reorder one that others may
have run. A damaged database is renamed to `renao.db.damaged-<time>`, and the daemon
starts with an empty one.

Tokens stay in the keychain, not here.

## Add something to the API

1. **Contract:** change or add a `.proto` in `../api/renao/daemon/v1`, with one
   service for each feature. Run `../api/generate.sh`. Never reuse or renumber a
   field. A change that would break an older app goes in `v2`.
2. **Feature:** write it in its own package in `internal/`, without gRPC.
3. **Translate:** add a file for it in `internal/api`, register it in `NewServer`,
   and connect it in `cmd/daemon`.
4. **App:** add it to `../client/src/daemon.rs`, with plain types. Then the screen,
   Figma first. See `../CLAUDE.md`.
5. **Check:** test each layer, and measure the memory again.

`session` is an example of all five: `session.proto`, `internal/session/account.go`,
`internal/api/session.go` and `daemon.rs`.

## Memory and CPU

Measured on 2026-12-30 on macOS: idle, with an empty folder.

| Program                      | Memory  | CPU in an idle minute |
| ---------------------------- | ------- | --------------------- |
| Daemon before the API        | 4.1 MB  |                       |
| Daemon with someone watching | 5.4 MB  | none                  |
| Daemon with set-up added     | 5.0 MB  | 0.01 s                |
| Daemon with its database     | 5.6 MB  | none                  |

Keep it under 15 MB. The app takes about 39 MB, plus 36 to 55 MB for the pixels of a
1360 × 860 window.

To measure it again, build it, run it and wait a minute:

    go build -ldflags="-s -w" -o /tmp/renao-daemon ./cmd/daemon
    footprint renao-daemon                      # memory
    ps -o time= -p $(pgrep renao-daemon)        # CPU time, before and after
