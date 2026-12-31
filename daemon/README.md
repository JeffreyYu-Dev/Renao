# Daemon

Watches and syncs folders in the background. That's its core. Everything else,
such as signing in, is a feature beside it. The app and the `renao` command
control it over a local socket, like Docker's app and command control its engine.

It runs on macOS and Linux.

## Run it

    go run ./cmd/daemon         # until you stop it
    go run ./cmd/renao login    # in another terminal. help lists the others

`renao status` shows how each folder is doing, and `renao changes` lists what was added,
edited, moved and deleted. Nothing is uploaded yet.

To sync a folder with one on another computer:

    go run ./cmd/renao libraries                      # what there is in this account
    go run ./cmd/renao connect <library> [folder]     # ~/Renao/<name> if no folder is given

Signing in needs the server. See `../server/README.md`.

| Setting             | What it is        | If not set                 |
| ------------------- | ----------------- | -------------------------- |
| `RENAO_SERVER_URL`  | The server        | `http://localhost:8080`    |
| `RENAO_SYNC_FOLDER` | A folder to sync, once signed in, until some are chosen in the app | Nothing |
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
                                                 ├─ cloud ───→ server
                                                 └─ syncengine (the core)

| Part                     | What it does                                            |
| ------------------------ | ------------------------------------------------------- |
| `../api`                 | The contract between the daemon and everyone else       |
| `cmd/daemon`             | Starts the parts and connects them                      |
| `cmd/renao`              | The command line. It only uses the API                  |
| `internal/syncengine`    | Notices what changes in the folders. See [Noticing changes](#noticing-changes) |
| `internal/folders`       | Which folders sync on this computer, for each person, and their libraries |
| `internal/cloud`         | Calls to the server for syncing. Makes libraries, and keeps their keys in memory |
| `internal/chunks`        | The two keys made from a library's key. Uploading adds the rest |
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
- Tokens and keys never go through the API or into the log. A library's key is never on disk.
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

## Accounts and libraries

- **Folders belong to whoever chose them.** They only sync while that person is signed in.
  Anybody else starts without folders. Without the server there's no telling who is signed
  in, so the last person's folders go on.
- **Each chosen folder is a library** on the server, unless it's inside another chosen one.
  The daemon picks the id and saves it first, so that trying again can't make two.
- **`renao connect`** gives a folder the library of another computer. A folder that's chosen
  already leaves the library it had, which stays on the server. It refuses a folder inside or
  around another chosen one. Without a folder it makes `~/Renao/<name>`, but never uses one
  with something in it, which could be somebody else's.
- **Keys.** `cloud.Keeper` gets each library's key when the daemon starts, and makes two
  others from it. If the server is away it tries again, at least every 5 minutes. The
  texts in `chunks/keys.go` can never change, or nobody can read their files.

## Noticing changes

The daemon remembers what every file looked like, in the `files` table, and compares
that with the folder. Events only say where to look. They get lost, and none come while
the daemon is off, so it also looks at everything when it starts and every 6 hours.

| File in `syncengine`               | What it does                                    |
| ---------------------------------- | ----------------------------------------------- |
| `watch_*.go`, `events_darwin.go`   | Puts events in the queue                        |
| `queue.go`                         | Where to look, and when: once it's quiet        |
| `look.go`                          | Lists folders, one after another                |
| `compare.go`                       | The rules for one folder. No disk, no database  |
| `comparison.go`                    | Goes through a whole look, and finds the moves  |
| `index.go`                         | The `files` table                               |
| `marker.go`, `root_darwin.go`      | Whether the folder is there                     |
| `engine.go`, `group.go`            | Runs it for one folder, and for all of them     |

- **Moves.** A new file is saved as added at once. At the end of a look, a missing file
  that has the same size, time and inode as an added one has moved there. So during a
  look, the table can say added for what turns out to be a move.
- **The marker.** Choosing a folder puts a hidden `.renao` in it, with an id that's also
  in the database. Without it, the folder is away, such as on a drive that isn't
  connected, and nothing in it counts as deleted. It's checked before each save.
- **Accents.** A Mac can write é in two ways, and events may use another one than the
  folder. Compare names with `spelling`, and save them as the folder spells them.
- **Files that stay open.** macOS only sends an event once they're closed. A log that
  never closes is seen when everything is looked at.
- **What isn't synced:** links, sockets and devices, names that aren't valid text, and
  other drives inside the folder. `renao status` counts them. `.renao` and what macOS
  keeps at the top of a drive (`.Trashes` and such) are left out without counting.
- **Memory.** Never hold all files at once. Each folder that's listed is compared, saved
  and forgotten before the next one.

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
| Daemon, signed in, with a library | 7.1 MB | none                |

With files, on the same day. "At the start" is the first look at a folder,
and the peak is at most 1 MB more:

| Files   | At the start | After copying them in | After a restart |
| ------- | ------------ | --------------------- | --------------- |
| None    | 6 MB         |                       | 6 MB            |
| 1,000   | 10 MB        | 11 MB                 | 9 MB            |
| 10,000  | 15 MB        | 16 MB                 | 14 MB           |
| 30,000  | 17 MB        | 19 MB                 | 16 MB           |
| 100,000 | 18 MB        | 19 MB                 | 17 MB           |

CPU time for 100,000 files: 1.8 s for the first look, 0.9 s after a restart, 2.3 s while
copying them in, 3 s after renaming their folder, and none in an idle minute. Copying
them in and deleting them again three times ends at 20 MB.

Keep it under 15 MB with an empty folder. It may take more with many files, up to about
75 MB, if it goes down again. The app takes about 39 MB, plus 36 to 55 MB for the pixels of a
1360 × 860 window.

To measure it again, build it, run it and wait a minute:

    go build -ldflags="-s -w" -o /tmp/renao-daemon ./cmd/daemon
    footprint renao-daemon                      # memory
    ps -o time= -p $(pgrep renao-daemon)        # CPU time, before and after
