# Notice every change: plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development
> (recommended) or superpowers:executing-plans to implement this plan task by task. Steps use
> checkboxes (`- [ ]`) for tracking.

**Goal:** The daemon knows what was added, edited, moved and deleted in each folder, whether or not it
was running, and `renao` can list it.

**Architecture:** The engine keeps a table of files in SQLite and compares it with the folder. Events
only say where to look. Comparing is pure code without disk or database, and `Group` runs one engine for
each folder.

**Stack:** Go 1.27, `rjeczalik/notify`, `modernc.org/sqlite`, `golang.org/x/sys`, grpc-go. No new
dependencies.

**Spec:** [Piece 1](../specs/2026-12-30-file-sync/1-notice-changes.md) and the
[overview](../specs/2026-12-30-file-sync/README.md)

## Rules for every task

- Work on a new branch, `notice-changes`, with one commit for each task.
- Only `daemon/`, `api/` and docs change. Nothing in `client/`.
- `syncengine` imports no feature and no gRPC. `folders` may import `syncengine`.
- Never delete, change or open the person's files. The only thing written in a folder is `.renao`.
- When a place couldn't be looked at, nothing in it changes in the table.
- macOS and Linux. Code for one system goes in `_darwin.go` or `_linux.go`.
- Paths in the table are inside the folder and use `/`. The top is `""`.
- Waits: quiet 2 s, still changing 5 min, marker 30 s, everything 6 h, or 10 min without events. They're
  fields, so tests can shorten them.
- The database has one connection. Finish reading rows before the next query.
- Run in `daemon/`: `go vet ./... && go test -race ./...`

## Review focus

1. Only capitals change, `photo.jpg` to `Photo.jpg`, on a Mac: a move, not a delete. `lstat` on the old
   name still works there, so names must come from listing the folder. (Task 2)
2. A drive or network folder mounted inside the folder goes away: its files aren't deleted. (Task 2)
3. A file name that isn't UTF-8, on Linux: counted as skipped, and the list still arrives. gRPC refuses
   such text. (Task 2)
4. A folder becomes a file with the same name, or the other way round. (Task 1)
5. The folder is renamed or its drive unplugged in the middle of a look: nothing counts as deleted.
   (Task 6)

## Files

In `daemon/internal/syncengine/`:

| File | Does |
| ---- | ---- |
| `compare.go` | Types, and the rules. Pure |
| `look.go`, `stat_darwin.go`, `stat_linux.go` | Lists folders |
| `index.go` | The `files` table |
| `queue.go` | What to look at, and when. Pure, the time is passed in |
| `marker.go` | `.renao/id` |
| `watch.go`, `watch_darwin.go`, `watch_linux.go` | Events into the queue |
| `engine.go`, `group.go` | One folder, and all of them |

Also: `database/migrations/0002_files.sql`, `folders/folders.go`, `api/sync.go`,
`../api/renao/daemon/v1/sync.proto`, `cmd/daemon/main.go`, `cmd/renao/main.go`.

---

### Task 1: The rules

**Files:** create `compare.go`, `compare_test.go`.

**Produces:**

```go
type Stat struct {
	Size, ModifiedNS, Inode int64
	Executable              bool
}

type Change string // "none", "added", "edited", "moved", "deleted"

const (
	None Change = "none"; Added Change = "added"; Edited Change = "edited"
	Moved Change = "moved"; Deleted Change = "deleted"
)

type File struct {
	ID        int64 // 0 until it's saved
	Path      string
	Stat      Stat
	Change    Change
	MovedFrom string // the path the server knows, if it's another one
}

type entry struct {
	dir, busy bool // busy: it changed a moment ago
	stat      Stat
}

// look is what was found. A folder that isn't in dirs wasn't listed, so nothing
// is known about what's in it.
type look struct {
	dirs       map[string]map[string]entry // folder, then name
	skipped    map[string]int              // in each listed folder, if any
	unreadable []string
}

type update struct {
	save   []File   // changed or new
	remove []int64  // rows that aren't needed any more
	again  []string // paths to look at again once they're quiet
}

// compare needs every file that's directly in a listed folder, and may get more.
func compare(files []File, l look) update
```

**The rules:**

- **Gone:** go down the path from the top. At the first listed folder that doesn't have the next part, or
  has it as the wrong kind (file or folder), the file is gone. If a part's folder isn't listed, skip that
  part. If nothing decides it, the file is unknown, and nothing happens.
- **There, busy:** `again`. No change.
- **There, same `Stat`:** nothing, unless it was `Deleted`.
- **There, otherwise:** `Added` stays `Added`. All others become `Edited`, `Deleted` too. `MovedFrom` stays.
- **New path, ready:** if a gone file has the same `Stat`, it's a move. Otherwise it's `Added`.
- **A move** keeps the `ID`. `None` becomes `Moved`, others keep their change. `MovedFrom` becomes the old
  path if it was empty and the file isn't `Added`. Back at `MovedFrom`: it's emptied, and `Moved` becomes
  `None`.
- **Gone, but a busy new path has its inode:** `again` for both paths, because a rename also counts as a
  recent change. No change.
- **Gone otherwise:** `Added` goes to `remove`. Others become `Deleted`, once.
- Everything is handled in path order, so results don't vary.

- [ ] **Write the tests**, as a table in `TestCompare` with files, look and the wanted update. One row for
  each rule and each of these:
  - `Added` then edited, moved, deleted. `Moved` then edited, moved again, moved back, deleted.
  - `Deleted` then there again gives `Edited`.
  - Two files swap names: both `Edited`, no moves.
  - A saves over B by renaming: B `Edited`, A gone.
  - A folder of three files is renamed: three moves.
  - Two gone files with equal `Stat` except for the inode: each pairs with its own.
  - `a` was a folder with `a/x`, and is now a file: `a/x` `Deleted`, `a` `Added`. And the reverse.
  - `a` isn't listed: nothing under it changes, also when the top is listed and has `a`.
  - The top is listed and has no `a`: `a/b/c` is gone though neither `a` nor `a/b` is listed.
- [ ] **Run** `go test ./internal/syncengine -run TestCompare`. It fails to build.
- [ ] **Write `compare`** and run it again. It passes.
- [ ] **Commit:** `Work out what changed in a folder`

### Task 2: Looking

**Files:** create `look.go`, `stat_darwin.go`, `stat_linux.go`, `look_test.go`.

**Uses:** `look`, `entry` and `Stat` from task 1.

**Produces:**

```go
// lookAll lists everything in root. A file is busy if it changed less than quiet ago.
func lookAll(ctx context.Context, root string, quiet time.Duration) (look, error)

// lookAt lists the folder that each path is in. If the path is a folder, it lists that
// too, with everything below if known says that nothing below it is known.
func lookAt(ctx context.Context, root string, paths []string, known func(dir string) (bool, error),
	quiet time.Duration) (look, error)

func changedAt(info fs.FileInfo) time.Time // ctime, one for each system
```

- Names come from listing the folder, never from asking for one path.
- Never follow links. Use what the listing says about each entry.
- `Stat` and `Dev` come from `*syscall.Stat_t`. A time in the future isn't busy, or it would wait forever.
- Leave out `.renao` anywhere. Leave out `.Trashes`, `.Spotlight-V100` and `.fseventsd` only directly in a
  root that is a drive, which means its device isn't its parent's.
- Count in `skipped`: links, anything else that's neither file nor folder, names that aren't UTF-8, and
  folders on another device than root. Such a folder is still an entry with `dir`, but isn't listed.
- A folder that can't be read goes in `unreadable`, and isn't in `dirs`. A folder that's gone when it's
  listed is left out, because its parent shows that.
- In `lookAt`, if the parent of a path is gone, list the nearest folder above that exists.
- An error comes back only if root can't be listed or ctx ended.

- [ ] **Write the tests** with real files in `t.TempDir()`:
  - `TestLookAll`: files, nested folders, an empty folder, `.DS_Store` and `.git/config` are all there.
    `.renao/x` isn't, at the top or deeper.
  - `TestSkips`: a link to a file outside, a link to a folder, and a FIFO: not in `dirs`, 3 skipped. On
    Linux also the name `"bad\xff"`.
  - `TestUnreadable`: a folder with mode 0: in `unreadable`, not in `dirs`. Skip the test for root.
  - `TestBusy`: a new file is busy with `quiet` an hour, and not with 0.
  - `TestCapitals`: rename `photo.jpg` to `Photo.jpg`, `lookAt` the old name: only `Photo.jpg` is there.
  - `TestLookAt`: a known folder isn't listed deeper, an unknown one is. A path in a folder that's gone.
  - `TestOtherDevice`: give the check as `sameDevice func(fs.FileInfo) bool` to an inner function, and
    refuse one folder. It's an entry, isn't listed, and `compare` leaves its files alone.
- [ ] **Run them.** They fail to build. **Write the code.** They pass.
- [ ] **Commit:** `List what's in a folder without following links`

### Task 3: The table

**Files:** create `database/migrations/0002_files.sql`, `index.go`, `index_test.go`.

```sql
-- The hidden marker that shows it's really this folder. See syncengine/marker.go.
ALTER TABLE folders ADD COLUMN marker TEXT NOT NULL DEFAULT '';

-- What each file looked like when the daemon last looked, and what changed since the server knew it.
CREATE TABLE files (
    id          INTEGER PRIMARY KEY,
    folder_id   INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    dir         TEXT NOT NULL,
    name        TEXT NOT NULL,
    size        INTEGER NOT NULL,
    modified_ns INTEGER NOT NULL,
    inode       INTEGER NOT NULL,
    executable  INTEGER NOT NULL,
    change      TEXT NOT NULL CHECK (change IN ('none', 'added', 'edited', 'moved', 'deleted')),
    moved_from  TEXT,
    UNIQUE (folder_id, dir, name)
) STRICT;

CREATE INDEX files_changed ON files (folder_id, dir, name) WHERE change <> 'none';
```

**Produces:**

```go
type index struct {
	db     *sql.DB
	folder int64
}

func (x index) all(ctx context.Context) ([]File, error)
// in returns the files directly in dirs and anywhere below deep, each once.
func (x index) in(ctx context.Context, dirs, deep []string) ([]File, error)
func (x index) knows(ctx context.Context, dir string) (bool, error) // any file below dir
func (x index) apply(ctx context.Context, u update) error           // all of it or nothing
func (x index) count(ctx context.Context) (int, error)              // files with a change
// changed returns up to limit changed files in path order, after one.
func (x index) changed(ctx context.Context, after File, limit int) ([]File, error)
```

Below `D` is `dir = D OR (dir > D||'/' AND dir < D||'0')`, because `0` comes right after `/`. Below the top
is everything. `apply` removes first, then saves.

- [ ] **Write the tests:**
  - `TestIndex`: save, read back, change, move and remove. Another folder's files never show up.
  - `TestBelow`: `a`, `a/b`, `a.txt`, `a0`, `ab/c`: below `a` is only what's in `a` and `a/b`. Names with
    `%`, `_`, `'` and spaces.
  - `TestApplyIsWhole`: one bad file in an update: nothing is saved.
  - `TestChangedInParts`: 1,203 changes, 500 at a time: each once, in order.
  - `TestFolderGone`: deleting the folder's row deletes its files.
- [ ] **Run them.** They fail. **Write the migration and the code.** They pass, and so do the tests of
  `internal/database`.
- [ ] **Commit:** `Remember what each file looked like`

### Task 4: When to look

**Files:** create `queue.go`, `queue_test.go`.

**Produces:**

```go
// queue is what to look at. Safe for concurrent use.
type queue struct{ /* quiet, longest time.Duration */ }

func newQueue(quiet, longest time.Duration) *queue
func (q *queue) add(path string, now time.Time)   // something happened there
func (q *queue) addAll(now time.Time)             // look at everything
func (q *queue) take(now time.Time) (paths []string, all bool)
// finish ends the last take. again are the paths that were busy.
func (q *queue) finish(again []string, now time.Time)
func (q *queue) tired(path string, now time.Time) bool // busy for longest or more
func (q *queue) next() (at time.Time, ok bool)
func (q *queue) changed() <-chan struct{} // next may be earlier now
```

- The first `add` or `addAll` is due after `quiet`. Later ones don't move that, so constant events can't hold
  it up. All paths that were added are taken together, so both sides of a rename are.
- Busy paths wait `quiet`, then twice as long each time, but never past `longest` after the first time. An
  `add` for a path that's waiting changes nothing.
- A path that was taken and isn't in `again` is forgotten, with its waiting time.
- More than 10,000 paths: forget them and look at everything. If that comes from `again`, after 5 × `quiet`.
- `add` during a look counts for the next one.

- [ ] **Write the tests**, passing in times:
  - `TestQueue`: due after 2 s, though an event comes every 100 ms. Taken once.
  - `TestBusyWaitsLonger`: with 2 s and 5 min, looks come 2, 6, 14, 30, 62, 126, 254 and 300 s after the
    first. `tired` is false until 300 s.
  - `TestEventsDontResetTheWait`, `TestForgets`, `TestAddWhileLooking`.
  - `TestTooMany`: 10,001 paths gives `all`, and no paths.
- [ ] **Run them.** They fail. **Write the code.** They pass with `-race`.
- [ ] **Commit:** `Wait until files are quiet`

### Task 5: The marker

**Files:** create `marker.go`, `marker_test.go`. Change `folders/folders.go` and its test, `api/folders.go`
and its test, `cmd/daemon/main.go` and its test.

**Produces:**

```go
// in syncengine
// MakeMarker makes .renao/id in folder, or keeps the one that's there, and returns what it says.
func MakeMarker(folder string) (string, error)
func hasMarker(folder, marker string) bool // false for an empty marker

// in folders
type Folder struct {
	ID           int64
	Path, Marker string
}
type Status struct {
	Folders []Folder
	Chosen  bool
}
func (s Status) Paths() []string
func (s Status) Roots() []Folder
```

- The marker is `crypto/rand.Text()`. `.renao` is 0700 and `id` is 0600. An existing one is kept, because the
  same USB drive can be chosen on two computers.
- An `id` that's empty or longer than 100 bytes is replaced. If `.renao` or `id` is a link, that's an error.
- `Set` makes a marker for each new folder, before saving. If it can't, that's a `*CantOpenError`.
- `Open` makes one for rows that have none, if the folder can be reached. If not, it logs that the folder has to
  be chosen again.
- `RENAO_SYNC_FOLDER`: until somebody has chosen, `Open` saves it as a row, so that it has an id. `Chosen` stays
  false. If it's missing, the row has no marker.

- [ ] **Write the tests:**
  - `TestMarker`: made, kept the second time, and found. Missing, different, or a link: not found.
  - `TestMarkerInReadOnlyFolder`: an error. Skip for root.
  - `folders`: a new folder has a marker on disk and in the database. A folder that stays keeps its id and marker.
    A read-only folder can't be chosen, and the list stays. A row without a marker gets one when opened.
  - `TestRoots` with the new types.
- [ ] **Run them.** They fail. **Write the code**, and fix what no longer builds. All of `go test ./...` passes.
- [ ] **Commit:** `Mark folders, so an unplugged drive isn't an empty one`

### Task 6: The engine

**Files:** rewrite `engine.go` and `engine_test.go`. Create `watch.go`, `watch_darwin.go`, `watch_linux.go`,
`group.go`, `group_test.go`. Change `cmd/daemon/main.go` and its test.

**Uses:** everything above.

**Produces:**

```go
type Folder struct {
	ID           int64
	Path, Marker string
}

type Phase int // Looking, Watching, Away

type State struct {
	Folder                       Folder
	Phase                        Phase
	Changes, Skipped, Unreadable int
}

type timing struct{ quiet, longest, marker, everything, unwatched time.Duration }

// Group syncs all folders.
func NewGroup(db *sql.DB) *Group
func (g *Group) Run(ctx context.Context, folders <-chan []Folder) // until folders closes
func (g *Group) Watch(ctx context.Context) <-chan []State         // at most 4 times a second
// Changes calls each with up to 500 changes of one folder at a time.
func (g *Group) Changes(ctx context.Context, each func(folder string, files []File) error) error

// watch adds to q what changes in folder. lost is for events that say others were lost.
func watch(folder string, q *queue) (stop func(), err error)
func lostEvents() []notify.Event // asked for by name on macOS, none on Linux
```

**One look:**

1. No marker: `Away`. Stop watching, and check again every 30 s. Once it's there: watch, then look at everything.
2. Take from the queue, and look.
3. Check the marker again. If it's gone, throw the look away and go to 1.
4. Clear `busy` for paths that are `tired`. Get the files with `all`, or with `in` for the listed folders and the
   taken paths. Compare, apply, and `finish`.
5. Send the new state if it differs.

- Watching starts before the first look, so nothing falls in between.
- One goroutine only moves events into the queue. The channel holds 1,024. If it still holds 1,023 or more after
  taking one, some may be lost: `addAll`.
- Also `addAll` for `FSEventsMustScanSubDirs`, `FSEventsUserDropped`, `FSEventsKernelDropped`, and a path outside the
  folder.
- If watching fails, such as at Linux's limit, log it and look at everything every 10 minutes.
- `skipped` and `unreadable` are kept for each folder that has any, and replaced when it's listed again.
- An error from the disk or database is logged, and everything is looked at again after 30 s. It never stops other
  folders or the daemon.
- `Group.Run` replaces `syncFolders`, and `cmd/daemon` turns `folders.Folder` into `syncengine.Folder`. An engine
  has stopped before `Run` starts another for the same folder.
- `process`, its chunking and its tests go. `mincdchash4` stays for piece 3.

- [ ] **Write the tests** with short waits, quiet 20 ms:
  - `TestNoticesWhileRunning`: add, edit, rename, delete, and rename a folder.
  - `TestNoticesWhileStopped`: the same, between two engines on one database.
  - `TestCopyIsOneChange`: a file that's written for 10 × quiet shows up once, with its last size.
  - `TestManyFiles`: 20,000 small files at once, all there in the end.
  - `TestAway`: with files in the table, rename the root away, put an empty folder in its place, then bring it back.
    `Away`, nothing deleted, and a file added in between is found.
  - `TestAwayDuringLook`: a hook between steps 2 and 3 removes the marker. Nothing changes.
  - `TestRandom`: 200 seeds, 100 random steps each: add, edit, rename, move, delete, swap names, on files and
    folders, with `lookAt` for the touched paths at random moments. No events, quiet 0. Afterwards the table without
    `Deleted` equals the folder, and the listed changes turn the starting table into it. Print the seed on failure.
  - `TestLostEvents`: on macOS the three signals count as lost, and an ordinary one doesn't.
  - `TestGroup`: folders come and go. A broken one doesn't stop the others. `Watch` sends the latest.
  - `cmd/daemon`: `TestSyncsChosenFolders` now uses `Group` instead of the log.
- [ ] **Run them.** They fail. **Write the code.** They pass 5 times in a row: `go test -race -count 5 ./internal/syncengine`
- [ ] **Commit:** `Notice every change in a folder`

### Task 7: The API and the command

**Files:** create `../api/renao/daemon/v1/sync.proto`, `internal/api/sync.go`, `sync_test.go`. Change
`internal/api/api.go`, `cmd/daemon/main.go`, `cmd/renao/main.go` and its test. Run `../api/generate.sh`.

```proto
service SyncService {
  // Sends each folder's state, then sends them again on each change, at most 4 times a second.
  rpc WatchSync(WatchSyncRequest) returns (stream WatchSyncResponse);

  // Lists what hasn't been uploaded yet, in parts, then ends.
  rpc ListChanges(ListChangesRequest) returns (stream ListChangesResponse);
}

message WatchSyncRequest {}
message WatchSyncResponse { repeated FolderSync folders = 1; }

message FolderSync {
  string path = 1;
  FolderPhase phase = 2;
  int64 changes = 3;
  // Links and other things that can't sync.
  int64 skipped = 4;
  // Folders inside it that the daemon isn't allowed to read.
  int64 unreadable = 5;
}

enum FolderPhase {
  FOLDER_PHASE_UNSPECIFIED = 0;
  FOLDER_PHASE_LOOKING = 1;
  FOLDER_PHASE_WATCHING = 2;
  // It isn't there, such as on a drive that isn't connected.
  FOLDER_PHASE_AWAY = 3;
}

message ListChangesRequest {}
message ListChangesResponse {
  string folder = 1;
  repeated FileChange changes = 2;
}

message FileChange {
  // Inside the folder, with /.
  string path = 1;
  ChangeKind kind = 2;
  string moved_from = 3;
}

enum ChangeKind {
  CHANGE_KIND_UNSPECIFIED = 0;
  CHANGE_KIND_ADDED = 1;
  CHANGE_KIND_EDITED = 2;
  CHANGE_KIND_MOVED = 3;
  CHANGE_KIND_DELETED = 4;
}
```

**Produces:** `NewServer(s Session, f Folders, y Sync)`, where `Sync` has `Watch` and `Changes` from `Group`.

`renao status`, after who is signed in:

```
/Users/ada/Documents: 3 changes to upload, 2 not synced
/Users/ada/Projects: nothing to upload, 1 folder can't be read
/Volumes/USB/Photos: not connected
/Users/ada/Music: looking for changes
```

"2 not synced" are the skipped ones. `renao changes`:

```
/Users/ada/Documents
  added    notes/plan.txt
  moved    b.txt, from old/b.txt
```

Without changes it says `Nothing to upload`. An older daemon answers `Unimplemented`: `status` then leaves the folders
out, and `changes` says `The daemon is too old for this. Update it.`

- [ ] **Write the tests:** `api`: both calls over a real socket with a fake, 1,203 changes in parts, an error in the
  middle doesn't show its details. `renao`: the exact output above, one change (`1 change`), and an older daemon.
- [ ] **Run them.** They fail. **Write the code.** All of `go test -race ./...` passes.
- [ ] **Commit:** `Show what changed with renao status and changes`

### Task 8: Try it for real

**Files:** `daemon/README.md`, the status in the spec's `README.md`.

- [ ] **Measure** as the README says: memory and CPU in an idle minute, with an empty folder and with 100,000 files in
  1,000 folders. Also the time to look at all of them, and memory again 5 minutes later. Idle has to stay under 15 MB. If
  it doesn't, stop and say so.
- [ ] **By hand on this Mac**, with a new test folder, its own `HOME` and its own `RENAO_SOCKET`. The
  database is found through `HOME`, so without that the test would change the real one: copy a big folder in
  with Finder, rename it, edit with an app that saves by renaming, stop the daemon, change things, start it. Then a disk
  image: choose a folder on it, eject it, and connect it again. `renao changes` is right each time.
- [ ] **On Linux** in Docker: `go test ./...`, without `-race` if the image has no C compiler.
- [ ] **Update the README:** the parts, the table, `renao changes`, the marker, what isn't synced, and the numbers.
- [ ] **Commit:** `Document how changes are noticed`
