# Setting up after sign-in: plan

**Goal:** two optional steps after the first sign-in on a computer: name and picture,
then folders to sync.

**Design:** [Setting up, in Figma](https://www.figma.com/design/tgIHU2UaoCQf3hXZMg3PSz/File-Sync-Desktop-App?node-id=158-31702).
Approved on 2026-12-30.

## Decisions

- **When it shows.** Until somebody has chosen folders on this computer, or skipped
  that step. The daemon remembers it, so quitting halfway shows the steps again.
- **Name and picture live on the server.** Once somebody changes one, signing in no
  longer replaces it with the provider's. Removing the picture counts as a change.
- **Pictures are kept in Postgres,** one per person, at a public address nobody can
  guess, like the providers' own. A new picture gets a new address.
- **The app makes the picture small:** a square from the middle, at most 512 × 512, as
  PNG. The server refuses anything over 1 MB, over 1024 × 1024, or not PNG or JPEG.
- **Folders live on this computer,** in the daemon's database. (At first in `folders.json`.)
  The daemon checks that it can open a folder, because permission is per program.
- **Nothing syncs until a folder is chosen.** `RENAO_SYNC_FOLDER` no longer has a
  default. If it's set, it's used until somebody chooses.
- **A folder inside another chosen one** stays in the list and is watched once.

- **Two states were added while building,** for a picture that can't be used and a
  save that fails. They use the message box from sign-in, and are in Figma.

## Review focus

1. Sign in again after changing the name or removing the picture: the change stays.
2. A file that isn't a picture, or a huge one: refused, and the old picture stays.
3. Photos from phones, which are stored on their side: shown upright.
4. A folder that's gone or not allowed: said so, and the list stays as it was.
5. An app with an older daemon that has no folder service: goes straight to Home.

## Tasks

- [x] **1. Server.** `migrations/0002_profile.sql`, `internal/auth/profile.go`:
  `SetName(ctx, userID, name)`, `SetPicture(ctx, userID, image)`,
  `RemovePicture(ctx, userID)`, `Picture(ctx, id)`. Routes `PATCH /me`,
  `PUT /me/picture`, `DELETE /me/picture`, `GET /pictures/:id`. Tests: focus 1 and 2.
- [x] **2. Contract.** `session.proto`: `SetName`, `SetPicture`, `GetPicture`, and
  `User.picture` and `own_picture`. New `folders.proto`: `CheckFolder`, `SetFolders`,
  `WatchFolders`.
- [x] **3. Daemon.** `internal/session/profile.go`, `internal/folders`,
  `internal/api/folders.go`, and `cmd/daemon` runs one engine per folder. Tests: focus
  4, restarts, nested folders, and watchers hear changes.
- [x] **4. App.** `daemon.rs` gets the calls, `picture.rs` makes pictures small, and
  `setup.rs` has the steps. Settings > Folders uses the daemon's list. Tests: every
  card, clicks, typing, drops, focus 3 and 5, and the whole way over a socket.
- [x] **5. Check it for real.** Server, Postgres, daemon and app pictures against Figma.
