# Daemon

Watches and syncs folders in the background. That's its core. Everything else,
such as signing in, is a feature beside it. The app and the `renao` command
control it over a local socket, like Docker's app and command control its engine.

It runs on macOS and Linux.

## Run it

    go run ./cmd/daemon         # until you stop it
    go run ./cmd/renao login    # in another terminal. help lists the others

`renao status` shows how each folder is doing. `renao changes` lists what was added, edited,
moved and deleted and isn't uploaded yet, what was changed on two computers, and what can't be
downloaded. Both ways go by themselves: a change is on another computer about 2 seconds after the
file is quiet.

If a file was changed on two computers, each keeps its own until somebody chooses:

    go run ./cmd/renao settle <file> mine      # or theirs, or both as separate files

With a folder, that's for all such files in it. See [Two edits](#two-edits).

To get something back:

    go run ./cmd/renao deleted                       # what can still be brought back, and for how long
    go run ./cmd/renao restore <file>                # a deleted file
    go run ./cmd/renao history <file>                # its versions, also if it's deleted
    go run ./cmd/renao restore <file> <version>      # an old version becomes the newest
    go run ./cmd/renao name <file> <version> <title> # to find it again. "" takes the title away

See [History](#history).

To stop for a while, or leave room for others:

    go run ./cmd/renao pause             # no uploads or downloads, until resume
    go run ./cmd/renao limit <KB>|off    # how much is uploaded in a second

Both are kept after a restart, and so is what the app sets.

To sync a folder with one on another computer:

    go run ./cmd/renao libraries                      # what there is in this account
    go run ./cmd/renao connect <library> [folder]     # ~/Renao/<name> if no folder is given

Signing in needs the server. See `../server/README.md`.

| Setting             | What it is        | If not set                 |
| ------------------- | ----------------- | -------------------------- |
| `RENAO_SERVER_URL`  | The server        | `http://localhost:8080`    |
| `RENAO_SYNC_FOLDER` | A folder to sync, once signed in, until some are chosen in the app | Nothing |
| `RENAO_SOCKET`      | The local socket  | See `internal/socket`      |
| `RENAO_UPLOADS_AT_ONCE` | How many chunks are sent at once, 1 to 16. As many are fetched | 4 |
| `RENAO_UPLOAD_LIMIT` | How fast all uploads together may be, in KB (1,000 bytes) a second, until somebody chooses that in the app or with `renao limit` | No limit |

The chosen folders are in the database. To see the steps after a first sign-in again,
stop the daemon and delete `renao.db`, `renao.db-wal` and `renao.db-shm`. See
[The database](#the-database).

## Test it

    go vet ./... && go test -race ./...

`TestRandomComputers` has two or three computers change the same files at random and settle them, with
crashes. After changing how files are put in place, run it with more seeds, about half a second each:

    SEEDS=1000 go test -run TestRandomComputers -timeout 60m ./internal/syncengine

`SEED` says which one is the first. The same seed can go another way, because of timing.

## Parts

    app ────────┐
                ├─ gRPC, local socket ─→ daemon ─┬─ api
    renao login ┘                                ├─ session ─→ server
                                                 ├─ folders
                                                 ├─ cloud ───→ server
                                                 └─ syncengine (the core), through cloud ─→ server, bucket

| Part                     | What it does                                            |
| ------------------------ | ------------------------------------------------------- |
| `../api`                 | The contract between the daemon and everyone else       |
| `cmd/daemon`             | Starts the parts and connects them                      |
| `cmd/renao`              | The command line. It only uses the API                  |
| `internal/syncengine`    | Notices what changes in the folders, uploads it, and downloads what changes elsewhere. See [Noticing changes](#noticing-changes), [Uploading](#uploading), [Downloading](#downloading), [Two edits](#two-edits), [Files](#files) and [History](#history) |
| `internal/folders`       | Which folders sync on this computer, for each person, and their libraries |
| `internal/cloud`         | Calls to the server for syncing, and sending to and fetching from signed links. Makes libraries, and keeps their keys in memory |
| `internal/chunks`        | Splits files into chunks, names, compresses and encrypts them, and back. No disk or network |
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
  one `Account`, because each refresh replaces the token. If the server refuses a token,
  call `Forget(token)`, and the next one is new. `cloud.Client` does that by itself, once.
- A feature that fails is logged, and syncing goes on.
- Tokens, keys and signed links never go through the API or into the log. A library's key is
  never on disk. `*url.Error` has the whole link in it, so never pass one on.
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
- **A folder that moved** keeps its library: the app's "Find it" connects it at its new place, and only if the old
  one isn't there. Its marker says that it's the same folder, so nothing is downloaded again. Without one, such as
  in a copy, the folder is new, and its files are compared with the library's.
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
| `clutter.go`                       | Which names are left out                        |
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
- **Clutter** isn't synced or counted either: `.DS_Store`, `desktop.ini`, `Thumbs.db` and names that
  start with `._`. Systems make those by themselves, so each computer keeps its own. If a sync empties
  a folder but for its `.DS_Store`, that goes with the folder.
- **Memory.** Never hold all files at once. Each folder that's listed is compared, saved
  and forgotten before the next one.

## What the app is told

The app follows one stream, `WatchSync`, with the numbers of each folder. It sends at most 4 times a second, and
nothing while nothing changes. Lists are asked for, and only when `revision` is another one.

| File in `syncengine` | What it does                                                    |
| -------------------- | --------------------------------------------------------------- |
| `group.go`           | How all folders are, for `WatchSync`                            |
| `progress.go`        | What's on its way, how far, and how fast                        |
| `waiting.go`         | What isn't uploaded or can't be downloaded, and why             |
| `finished.go`        | The last 1,000 files that went up or down, in the `finished` table |
| `settings.go`        | Pausing, and the upload speed, in the `settings` table          |
| `rename.go`          | Gives a file whose name is taken another one. Never over another file |
| `open.go`            | Downloads an old version to look at it                          |

- **Pausing** and the upload speed are about this computer, whoever is signed in. What changes is still noticed.
- **Versions that are opened** go in `Renao/versions` in the user's cache folder, and can only be read. They're
  removed after a day, and when the daemon starts.

## Uploading

After each look, `sender.go` sends what the `files` table says has changed.

    split → name → is it there already? → compress → encrypt → bucket → finish

| File in `syncengine` | What it does                                                    |
| -------------------- | --------------------------------------------------------------- |
| `sender.go`          | What to send next, for one folder. Moves and deletes go first    |
| `worker.go`          | Waits for work or after trouble, for uploads and downloads       |
| `upload.go`          | One upload, from splitting to finishing                         |
| `outbox.go`          | Open uploads and what has to be sent, in the database           |
| `agreed.go`          | What an answer changes in the table. No disk, no network        |
| `server.go`          | What it needs from the server. `cloud.Client` does it           |

- **Saved before it's sent.** The chunk list and the upload's id are in the database before the
  server hears of them, and moves and deletes are noted too. After a crash it asks what's
  missing and sends only that.
- **Two lanes for the whole computer:** files over 8 MB, and the rest. So a large video doesn't
  hold up a small edit. They share the chunks that may be sent at once, and large files leave at
  least one of those to small ones.
- **Files that change while they're sent.** Each chunk is hashed again just before. If it differs,
  the file is split again, and only new chunks are sent. A file that never stops changing, such as
  the disk of a running virtual machine, waits until it rests.
- **Only touched, not changed:** nothing is sent.
- **Without internet** it tries again after 1 second, then twice as long each time, up to 5 minutes.
- **Files that wait.** One file never holds up others. `renao status` counts these, and
  `renao changes` says why. The file on disk always stays as it is:

| Reason                | Tried again, besides when it changes here            |
| --------------------- | ---------------------------------------------------- |
| The name is taken     | Each hour, and when a move or delete frees a name. Another file has it, apart from capitals and accents |
| Can't be read         | Each hour                                            |
| Too large, over 100 GB | No                                                  |
| Sending fails         | Each hour, after 5 tries in a row                    |
| The storage is full   | Each hour. Moves, deletes and files whose chunks the server has still go |

Chunks are 512 KB to 2 MB, set in `chunks/split.go`. To compare other sizes on a folder of yours:

    CHUNK_CORPUS=<folder> go test -run '^$' -bench ChunkSizes ./internal/chunks

What it said is in [the spec](../docs/superpowers/specs/2026-12-30-file-sync/3-upload.md#tuning-chunk-sizes).

## Downloading

`listen.go` keeps one connection open, on which the server says that a library changed.
`receiver.go` then asks what changed, and keeps that in the `incoming` table until it's done.

    news → what has to be done? → copy or fetch chunks → decrypt → check → put in place

| File in `syncengine`    | What it does                                                    |
| ----------------------- | --------------------------------------------------------------- |
| `listen.go`             | Hears that there's news, for all folders                        |
| `incoming.go`           | The `incoming` table: what the server has that isn't here yet   |
| `arrived.go`            | The rules for one file. No disk, no network                     |
| `receiver.go`           | What to do next, for one folder. Deletes and moves go first     |
| `order.go`              | Moves that are in each other's way                              |
| `download.go`           | Puts new versions together in `.renao/incoming`                 |
| `place.go`              | Puts, moves and removes files in the folder                     |
| `ground.go`, `swap_*.go` | Folders and paths that can't lead anywhere else                |

- **Nothing here is lost.** A file is only replaced, moved or removed if it's still what the server
  and this computer agreed on. That's checked just before and again after, when the old one is in
  `.renao/incoming`. If somebody saved in between, it goes back, or is kept beside the
  new one as `name (kept 2026-12-31 10.04).txt`.
- **Noted before it's done.** `incoming.doing` says what is about to happen on disk. After a crash,
  that's finished or undone before anything else.
- **Whole files only.** A version is hashed before it goes in the folder, so a program never sees half
  of one. An unfinished file stays in `.renao/incoming`, and goes on from there.
- **Only what's new is fetched.** Chunks that the old file has are copied from it.
- **Paths from the server** are refused if they're absolute, have `..`, start with `.renao` or go
  through a link.
- **Never change a row that's `sending` or `asked`.** An answer is on its way. News about that file
  waits as `queued`. While the server may have finished an upload of new files without its answer being
  here (`uploads.asked`), news about any unknown file waits too, because it could be about one of those.
- **Lanes of their own.** Large files and small ones go side by side, as with uploads.
- **Finished is finished.** A version that's complete is put in place although there's newer news by
  then. Or a file that's edited often would never arrive.
- **100 MB always stays free** on the disk. That's asked for the whole file before any of it is written,
  and what other folders' downloads still need counts as used.

exFAT and HFS+ drives, such as USB sticks, have known problems:

- Drives that can't swap files, such as exFAT, get a plain rename over the old file. An edit that's saved in
  that very instant, or by a program that has the old file open, is lost.
- exFAT and HFS+ write accents in their own way. If a file with an accent is deleted here, and a new one with
  its name arrives before the next look, the folder stops syncing.
- On exFAT every file looks like one that can be run. So if a copy of the library is already there when
  it's connected, files with the same contents count as changed on two computers.

What can't be downloaded waits, and the file here stays as it is:

| Reason                | Tried again, besides when it changes there or here   |
| --------------------- | ---------------------------------------------------- |
| The name is taken     | Each hour. Another file is here at its path          |
| No room               | Each hour                                            |
| Can't be saved here   | Each hour. A folder may be read-only, or the path is refused |
| Downloading fails     | Each hour. A chunk is damaged or missing             |

## Two edits

If a file is changed on two computers before it synced, the edit that reaches the server second becomes
a side branch of the same file, by itself. So the server has both, and nothing can get lost.

| File in `syncengine` | What it does                                                    |
| -------------------- | --------------------------------------------------------------- |
| `edits.go`           | The `edits` table: which versions of a file there are to choose from |
| `settle.go`          | What mine, theirs and both mean for each file, and asking the server |

- **Each computer keeps the file it has** until somebody settles it. The one that was second goes on
  with its side branch, and its next edits go there. All others follow the main line.
- **Two files at one path,** such as when a folder with files is connected, are two edits of one file as
  well. If the file here is only an older version, it's updated without a question.
- **`renao settle`** changes nothing on this computer. It tells the server which version wins, and that
  comes back as news, like any other change. It can be done on any computer.

| Choice   | What every computer gets                                                |
| -------- | ----------------------------------------------------------------------- |
| `mine`   | The version on this computer                                            |
| `theirs` | The other one. If there are several, say which: `theirs "MacBook Pro"`  |
| `both`   | The main line's, and the others beside it, as `Report (MacBook Pro).docx` |

- **To merge them,** put the merged contents in the file, wait until it's uploaded, and say `mine`.
- **It's refused** if somebody changed the file since, or if the latest edit here isn't on the server yet.
  Or a version would win over one that nobody has seen.
- **All versions stay** in the file's history, whatever was chosen.
- **Deleting such a file:** where the side branch is, that gives up its edit, and the main line's version comes
  back. Elsewhere the side branch becomes the main line, because an edit beats a delete.
- **If the daemon's database is lost,** files that were edited since they last synced count as changed on two
  computers after the folder is connected again. There's no telling what they were based on.

## Files

The app shows the folders that sync, and changes what's in them, only through the daemon. So one place knows what's
being downloaded and what the server has. What's changed here is noticed and synced like a change in Finder. None of it
needs the server.

| File in `syncengine`      | What it does                                                          |
| ------------------------- | --------------------------------------------------------------------- |
| `list.go`                 | What's in a folder: read from the disk, with how each file syncs from the database |
| `change.go`               | Makes, moves, copies and deletes                                       |
| `copier.go`, `clone_*.go` | Copies contents. On the same disk, the copy takes no space until one of them changes, if the disk can do that |

- **Nothing is ever replaced.** When something is made, moved or copied and its name is taken, it gets a number. Only
  `RenameFile` says that the name is taken.
- **Deleting is refused** with `NOT_SENT` if the server doesn't have something as it is here, because then nobody could
  bring it back. With `for_good` it goes anyway, after the app has asked.
- **Restoring is refused** until the server knows about the delete, about 2 seconds later. The app's Undo waits for that.
- **Empty folders don't sync.** They're listed, but nothing about them changes `revision`. The app lists a folder again
  after changing it, and when somebody comes back to the app.
- **Each path has its own result.** If one can't be moved, the others still are.

## History

The server keeps the versions. Nothing about them is in the daemon's database, so without the server there's no
history. `history.go` in `syncengine` finds out which file is meant, and asks.

- **A path is the file that's here,** also if it was moved. If there's none, it's the last one that was deleted there.
  To get back a file whose name another one has now, rename that one first.
- **`renao restore`** changes nothing on this computer. The server makes a new version with the old chunks, and that
  comes back as news. So nothing is sent, and it can be undone in the same way.
- **It's refused** while the file has an edit that isn't on the server yet, or that would become a second edit. Also if
  it has two edits already.
- **Files that are gone for good.** 30 days after a delete, the server has nothing left of a file but its id. If a
  computer was off for that long, its copy goes too. If somebody edited or moved that copy, it's uploaded as a new file.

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
| Daemon with uploading added  | 7.4 MB  | none                  |
| Daemon with downloading added, on 2026-12-31 | 8.7 MB | none     |
| Daemon with two edits added, on 2026-12-31 | 8.4 to 9.8 MB | none |
| Daemon with what the app shows added, on 2026-12-31 | 8.9 to 9.0 MB | none |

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

While uploading to a server and a bucket on the same computer, on the same day:

| What               | Time   | Peak  | 43 minutes later | CPU time |
| ------------------ | ------ | ----- | ---------------- | -------- |
| A 1 GB file        | 12.3 s | 50 MB | 19 MB            | 5.5 s    |
| 10,000 small files | 39.1 s | 29 MB | 24 MB            | 3.4 s    |

Killing it 20 times while it sent a 2 GB file cost 1.5 MB a time on average, sent again. The most
it can cost is 4 chunks, 8 MB.

While downloading the same, on 2026-12-31:

| What               | Time  | Peak  | 5 minutes later | CPU time |
| ------------------ | ----- | ----- | --------------- | -------- |
| A 1 GB file        | 6.0 s | 29 MB | 15 MB           | 4.3 s    |
| 10,000 small files | 7.7 s | 20 MB | 20 MB           | 6.3 s    |

Killing it 20 times while it downloaded a 2 GB file cost 16 chunks in all, fetched again. The most it can
cost is 4 chunks each time.

Connecting a folder with 10,000 small files that are all different from the library's, on the same day: 31 MB at its peak, and
28 MB a minute after they were settled. Taking the other version of all of them peaked at 30 to 36 MB. Settling takes about
2 ms for each file, on the server.

Listing a folder with 10,000 files for the app, on 2027-01-01: 0.1 s, with the count of everything in it. Doing that 100
times one after another, right after uploading them, took memory from 28 MB to 33 to 37 MB, with a peak of 52 MB.

Keep it under 15 MB with an empty folder. It may take more with many files, up to about
75 MB, if it goes down again. The app takes about 39 MB, plus 36 to 55 MB for the pixels of a
1360 × 860 window.

To measure it again, build it, run it and wait a minute:

    go build -ldflags="-s -w" -o /tmp/renao-daemon ./cmd/daemon
    footprint renao-daemon                      # memory
    ps -o time= -p $(pgrep renao-daemon)        # CPU time, before and after
