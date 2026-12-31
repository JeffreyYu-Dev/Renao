# Less memory for big folders: handoff

For a new chat. The owner approved the three changes below on 2026-12-30. No UI work.

**Done on 2026-12-30.** The three changes left 100,000 files at 32 MB after copying them in, because the library for
macOS's events remembered every file. With our own watcher it's 19 MB. The owner is fine with up to about 75 MB if it
goes down again. The numbers are in `daemon/README.md`.

**Goal:** the daemon stays under 15 MB when idle, also after looking at 100,000 files and after they're copied in.

**Where things are:** branch `notice-changes`, not pushed. Piece 1 of file sync (`2026-12-30-notice-changes.md`,
spec in `../specs/2026-12-30-file-sync/`) works and is tested. Left of its task 8 are the README, the spec status and
the final review. They come after this, because the README needs the new numbers.

The code is in `daemon/internal/syncengine`: `look.go` lists, `compare.go` decides, `index.go` saves, `queue.go` says
where to look, `engine.go` runs it. Read `daemon/README.md` first.

## Measured

macOS, `footprint`, after `debug.FreeOSMemory()` was added to the end of each full look:

| Files   | At start | After copying them in |
| ------- | -------- | --------------------- |
| 0       | 7 MB     |                       |
| 1,000   | 10 MB    | 13 MB                 |
| 10,000  | 17 MB    | 22 MB                 |
| 30,000  | 21 MB    | 30 MB                 |
| 100,000 | 25 MB    | 44 MB                 |

- Not a leak: Go has 0.6 MB in use after a full look. The rest is left over from the peak (22 to 34 MB in use): pages
  macOS still counts, and about 8 MB outside Go's heap, probably SQLite's allocator.
- `GOGC=25`, `GOMEMLIMIT` and fewer threads didn't get every case under 15 MB.
- 100,000 files: first look 1.5 s, again after a restart 0.6 s, copying in about 6.5 s of CPU, idle none.

## The changes

Profile first (memory and CPU, both at start and while copying in), because the causes of 2 and 3 are guesses. Measure
after each change, and stop once every row is under 15 MB. If that doesn't work, say so and ask.

1. **Compare one folder at a time.** Now `look` holds every file on disk and `index.all` every file in the table.
   Instead: list a folder, read its rows, decide, save, forget.
2. **Save in small batches**, not everything in one transaction.
3. **Queue folders when a lot changes at once.** The queue holds up to 10,000 paths (`maxPaths`), and with more it looks
   at everything. During a big copy that probably happens again and again.

### What makes change 1 hard

- **Moves between folders.** For a new file, look for a row with the same `Stat` (not only the inode, which gets used
  again), then check whether that row's path still has that file. If not, it's a move. This needs an index on the inode,
  in a new migration `0003`.
- **Missing files wait until the end of the look.** The old place can come before the new one, and a file that's already
  marked deleted counts as added when it turns up elsewhere, so marking it early would lose the move.
- **Swaps:** `a` and `b` can trade places. `(folder_id, dir, name)` is unique, so the order of saving matters.
- **A rename makes a file busy.** Its old path then has to be looked at again, not marked deleted.
- **An ejected drive must never look like deleted files.** Check the marker after listing and before each save, and
  before the missing files are marked.
- **Folders that weren't listed or can't be read** say nothing about their files.
- **Stopping halfway** must leave a table that the next look puts right.
- SQLite has one connection: finish reading rows before the next query.

## Working on it

- Tests first, one commit for each change. `random_test.go` (200 seeds) and `TestFolderSwapped` guard the comparing.
- The git-ignored `.superpowers/sdd/2026-12-30-notice-changes/` has `progress.md` with every ruling, which the last
  message of piece 1 has to list, and these scripts:
  - `all.sh`: every daemon test on macOS and on Linux in Docker.
  - `sizes.sh` and `mem4.sh`: the measurements. They need a new folder in place of `/private/tmp/rn8.D9Gb`, with
    `many/` (`folder 0000` to `folder 0999`, 100 small files in each) and the built `rn8-daemon.free` and `renao`.
    `mem4.sh` also needs `rn8-daemon.new`, the build to compare with.
- Test daemons need their own `HOME`, `RENAO_SOCKET` and `RENAO_SERVER_URL`. The owner may have one running: leave it
  alone, and only stop programs you started.
- Measure from outside, and don't run `renao status` before: it makes the daemon start `security`, which may raise the
  numbers.
- `docs/ui-features.md` is the owner's and isn't committed. Leave it.
