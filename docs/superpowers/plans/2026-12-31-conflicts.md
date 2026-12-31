# Two edits and clashing names: plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task by
> task, in one session, with one review of the whole branch at the end. Steps use checkboxes (`- [ ]`) for
> tracking.

**Goal:** No order of edits on several computers loses anybody's work, and everything that needs a person is in one list.

**Architecture:** An edit that comes second goes to the server as a side branch of the same file, by itself. Every computer
hears which files have side branches and keeps the file it has. `renao settle` tells the server which version wins, and the
result reaches all computers as an ordinary download.

**Stack:** Go 1.27, Postgres, SQLite, gRPC. No new dependencies.

**Spec:** [Piece 5](../specs/2026-12-30-file-sync/5-conflicts.md), the [overview](../specs/2026-12-30-file-sync/README.md) and the
[handoff](../handoffs/2026-12-31-conflicts.md)

## Confirmed by Jeffrey on 2026-12-31

- **The spec as it's written:** side branches, each computer keeps its file until somebody chooses, `renao settle <file> mine|theirs|both`.
- **The daemon sends an outdated edit as a side branch by itself,** without asking.
- **The same path with other contents, when a folder is joined,** is two edits of one file. So are two new files with the same
  name from two computers. Names that differ in capitals still wait for a rename.
- **Clutter doesn't sync:** `.DS_Store`, `._*`, `desktop.ini` and `Thumbs.db`, in any folder. This replaces "nothing is left out as
  junk" and "the last edit wins". `.git` and temporary files still sync. What's on the server stays there until piece 6.

## Decisions to check

The spec leaves these open, or they change something in it.

1. **`theirs` with three or more versions needs a name:** `renao settle <file> theirs "MacBook Pro"`. Without one, it lists the
   computers. Settling always ends all side branches of a file at once, so there's never half an answer.
2. **`renao settle <folder> mine`** settles everything in that folder. That's the one answer for a joined folder.
3. **Settling is refused if something changed since:** another computer has a newer version, or the latest edit here isn't on the
   server yet. Otherwise somebody would replace a version they never heard of.
4. **Deleting a file that has two edits.** On the computer with the side branch, that gives up its edit, and the main line comes
   back. Elsewhere, the side branch becomes the main line and comes back, because an edit beats a delete. Both stay in the history.
5. **Old contents aren't an edit.** If a joined folder has a file as it was in an earlier version, it's simply updated. Otherwise a
   computer that lost its database and was behind would ask about every file that had changed. If somebody went back to those
   contents on purpose, they get the newer ones, and theirs are in the history.
6. **Merge both** needs nothing extra: put the merged contents in the file here, and say `mine`. The app can do the same. So an
   upload can't say that it merges a side branch, as the spec has it.
7. **A file `Photo` and a folder `photo/`** stay as they are now. The server takes both, and a computer that can't have both
   lists one as a taken name. Refusing it on the server needs a new index over all folders, for something this rare. A test
   makes sure that nothing is lost.
8. **A folder that a sync emptied goes even if `.DS_Store` is still in it.** Otherwise deleted folders would stay behind on every
   Mac. Any other clutter keeps the folder, because it could be somebody's own file.
9. **After the update, each daemon asks for the whole list once.** It could have missed side branches from before it knew of them.

Not now: merging contents automatically, comparing two versions, the app (piece 7), and "no room in the cloud" (piece 6 brings the limit).

## Rules for every task

- Work on a new branch, `conflicts`, from an up-to-date `main`. One commit for each task. This plan is in the first one.
  Ask before pushing.
- The test comes first, and has to fail for the right reason before the code is written.
- The core imports no feature, and only `cmd/daemon` connects them. Only `internal/api`, `cmd/renao` and `daemon.rs` know gRPC.
- Keys, tokens and signed links never go in a log, an error or the API.
- Only `libraries.MayUse` decides who may use a library. Somebody else's is "not found".
- Never change a migration that exists. New: `0005` for the server and `0007` for the daemon. Tasks 1 and 5 both write `0007`, so
  run this branch only with databases of its own until it's done.
- **Nothing that could be somebody's only copy is ever deleted or replaced.** Only `placer` changes the disk.
- Never change a row that's `sending` or `asked`. An answer is on its way.
- SQLite has one connection: finish reading rows before the next query.
- Nothing changes in `client/`.
- After each change to `place.go` or `arrived.go`: `SEEDS=5000 go test -run TestRandomComputers -timeout 60m ./internal/syncengine`
- Run in `daemon/`: `go vet ./... && go test -race ./...`
- Run in `server/`: `TEST_DATABASE_URL=postgres://renao:renao@localhost:5432/renao TEST_BUCKET_URL=http://localhost:8333 go test ./...`.
  Skipped tests don't count as passing.

## Review focus

1. Somebody goes on editing on the MacBook while the iMac settles it: that edit isn't replaced. It's a new side branch. (Task 6)
2. Three computers edit one file while offline: one answer settles it for all three. (Tasks 3, 7)
3. Two computers have the same name: `theirs` doesn't guess, and says so. (Task 7)
4. A joined folder with 2,500 different files: one command settles all of them. (Task 7)
5. An edit is on its way up in the very moment that the main line gets a version with the same contents: no question. (Task 2)

## Files

| File | Does |
| ---- | ---- |
| `server/internal/database/migrations/0005_side_branches.sql` | The table from the spec |
| `server/internal/files/branches.go` | Making, extending and ending side branches |
| `server/internal/files/settle.go` | `Settle` |
| `daemon/internal/database/migrations/0007_conflicts.sql` | `files.branch`, `edits`, and what waited before |
| `daemon/internal/syncengine/clutter.go` | Which names don't sync |
| `daemon/internal/syncengine/edits.go` | The `edits` table: which versions there are to choose from |
| `daemon/internal/syncengine/settle.go` | What `mine`, `theirs` and `both` mean for each file, and asking the server |

Also changed: `commit.go`, `changes.go`, `changes_since.go`, `uploads.go`, `httpapi.go` and `httpapi/files.go` on the server. In the
daemon `look.go`, `ground.go`, `agreed.go`, `arrived.go`, `incoming.go`, `outbox.go`, `index.go`, `upload.go`, `sender.go`, `engine.go`, `group.go`,
`server.go`, `cloud/files.go`, `cloud/receive.go`, `sync.proto`, `api/sync.go`, `cmd/renao/main.go`, `cmd/renao/sync.go`, and the tests beside each.

---

### Task 1: Leave clutter out

**Files:** create `clutter.go`, its test, and `0007_conflicts.sql`. Change `look.go`, `ground.go`, `incoming.go`, and in the specs
`README.md`, `1-notice-changes.md` and `5-conflicts.md`.

**Produces:** `func isClutter(name string) bool`: `.DS_Store`, `desktop.ini` and `Thumbs.db` in any capitals, and names that start with `._`.

- `walk.read` leaves out regular files that are clutter, without counting them. A folder with such a name is looked into.
- `hear` skips news about clutter that isn't known here.
- `removeEmpty` removes `.DS_Store` if nothing else is left in the folder, and then the folder. Only a regular file with exactly that name.
- The migration takes clutter out of `files` and `incoming`, or it would look deleted, and other computers would lose theirs. Rows
  in `incoming` with `doing` stay, for `recover`. In SQL, `_` stands for any letter in `LIKE`, so use `substr(name, 1, 2) = '._'`.

- [x] **Write the tests:**
  - `TestIsClutter`: each name, `Desktop.ini`, `._a.txt`, and not `.DS_Store.txt`, `_a`, `.gitignore`.
  - `TestLookAll`: `.DS_Store` isn't there anymore, `.git/config` is, `skipped` is 0, and `._folder/a.txt` is there.
  - `TestClutterStays`: a database from before the migration that has `.DS_Store` agreed: after it, nothing is sent, and the file is still
    on both disks. News about one isn't downloaded, and doesn't stay in `incoming`.
  - `TestEmptiedFolder`: a folder deleted elsewhere goes with its `.DS_Store`. One with `._mine` or `desktop.ini` stays, with everything in it.
- [x] **Run them.** They fail. **Write the code.** They pass.
- [x] **Commit,** with this plan and the changed specs: `Leave .DS_Store and such out`

### Task 2: The server keeps side branches

**Files:** create `0005_side_branches.sql`, `branches.go`, `branches_test.go`. Change `commit.go`, `changes.go`, `changes_since.go`, `uploads.go`.

**Produces:**

```sql
CREATE TABLE side_branches (
    id          uuid PRIMARY KEY,
    file_id     uuid NOT NULL REFERENCES files (id),
    version_id  uuid NOT NULL REFERENCES versions (id), -- the newest on it
    device_name text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX side_branches_file ON side_branches (file_id);
```

```go
const Branched Result = "branched" // it's on a side branch, because somebody else was first

// NewVersion also has:
Side bool `json:"side"` // make it a side branch if it's outdated. Only then may an edit have no BasedOn
// Outcome also has. With NameTaken, FileID and Change say which file has exactly this path, if one does:
Branch uuid.UUID `json:"branch"` // none on the main line. VersionID is the newest on it
// Change also has:
Branch uuid.UUID `json:"branch"` // the side branch that the deleted file was on, or none
// File also has:
Device   string   `json:"device"` // where its newest version was made
Branches []Branch `json:"branches"` // the oldest first

type Branch struct {
	ID        uuid.UUID `json:"id"`
	VersionID uuid.UUID `json:"version_id"`
	Device    string    `json:"device"`
}
```

`commit`, from top to bottom. "Same" is the same `content_id` and `executable`. "Up to date" means that `BasedOn` is the newest version,
or has the same contents as that: settling makes a version with old contents, and an edit from just before that isn't a second one.

| The edit | Answer |
| -------- | ------ |
| A new file, and the path is free | `committed` |
| A new file, exactly this path is taken: same as the main line | `committed`, with that version |
| — same as the newest on a side branch | `branched`, with that one. So a computer that lost its database finds its branch |
| — same as any earlier version | `committed`, with that old version. Its news follows |
| — otherwise | `name_taken`, with `FileID` |
| A new file, and the name only differs in capitals | `name_taken`, without `FileID` |
| Of a deleted file | As before |
| Same as the main line | `committed`. If it's based on a side branch's newest, that branch ends |
| Based on the newest of a side branch | `branched`: a new version on it, or none if it's the same |
| Up to date | `committed`. Side branches with the same contents end |
| Outdated, without `Side` | `outdated` |
| — no `BasedOn`, and same as any earlier version | `committed`, with that old version |
| — same as the newest on a side branch | `branched`, with that one |
| — otherwise | `branched`: a new side branch, whose version has `BasedOn` as its parent |

`Apply`, for a delete:

| The delete is | What happens |
| ------------- | ------------ |
| Up to date, and there are no side branches | Deleted |
| Up to date, and there are some | `outdated`. The oldest one ends as a new version on the main line, with both as parents |
| With `Branch` | `committed`. That side branch ends if `BasedOn` is its newest. The file gets a new change number either way, so that the main line comes back there |
| Otherwise | `outdated` |

- A version's number is now the file's highest plus one, because side branches have numbers too.
- Everything that begins, extends or ends a side branch gives the file a new change number. A deleted file never has side branches.
- `Changes` reads files and branches in one query, so they always belong together.

- [x] **Write the tests:**
  - `TestSideBranch`: each row of the first table, with the answer, `parent_id`, the number and what `Changes` says. Without `side`, the
    answers of piece 4.
  - `TestDeleteWithBranches`: each row of the second, and each sent twice: the second answer is the same or `outdated`, and nothing more changes.
  - `TestTwoEditsAtOnce`: 50 times, two and three uploads based on one version finish at the same moment: always one main line, one or two
    side branches, and numbers without gaps.
  - `TestSameContentsLater`: V5 becomes V7 with V5's contents. An edit based on V5 is `committed`. The main line reaches a side
    branch's contents: it ends.
  - `TestUploadInvalid`: an edit without `based_on` and without `side` is `ErrInvalid`.
- [x] **Run them.** They fail. **Write the code.** They pass, and so do those of piece 4.
- [x] **Commit:** `Keep an edit that came second as a side branch`

### Task 3: The server settles

**Files:** create `settle.go`, `settle_test.go`. Change `httpapi.go`, `httpapi/files.go` and their tests.

**Produces:**

```go
type Settling struct {
	FileID   uuid.UUID   `json:"file_id"`
	Keep     uuid.UUID   `json:"keep"`     // one of Seen. None if they become separate files
	Separate bool        `json:"separate"`
	Seen     []uuid.UUID `json:"seen"`     // the newest of the main line and of each side branch, in any order
}
// Settle ends all side branches of up to 1,000 files, all at once, and answers for each.
func (s *Service) Settle(ctx context.Context, by Author, library uuid.UUID, files []Settling) ([]Outcome, error)
```

`POST /libraries/:id/settle` with `{"files": [...]}` answers `{"results": [...]}`, in the same order. It's in the `slow` group and in
`fileRoutes`. The spec has `POST /files/:id/settle`, but a joined folder can have thousands of files.

- If `Seen` isn't exactly what there is now, or there are no side branches: `outdated`, and nothing changes.
- **Keep:** for each side branch, the oldest first, a new version with the contents of `Keep`. `parent_id` is the one before and
  `merged_id` is that branch's newest. Then the branch goes. No chunk is sent.
- **Separate:** the main line stays as it is. Each side branch becomes a new file with its contents as v1, called
  `Soil report (MacBook Pro).docx`, or `Soil report (MacBook Pro 2).docx` if that's taken. Then the branch goes, and its versions stay.
- In a device name, `/` and control characters become `-`. The name is cut before its ending so that it stays within 255 bytes.

- [x] **Write the tests:**
  - `TestSettle`: keep the main line, keep a side branch, and separate, each with one and with three side branches: contents,
    parents, numbers, paths, and all old versions are still there. `Changes` lists every file that changed.
  - `TestSettleOutdated`: a newer main line, a newer side branch, one more side branch, and settled already.
  - `TestSeparateNames`: taken names, other capitals, `.bashrc`, a file without an ending, a device called `a/b`, 255 bytes with accents.
  - `TestSettleInvalid`: none, 1,001, the same file twice, `Keep` that isn't in `Seen`, both or neither of `Keep` and `Separate`. Somebody
    else's library or file.
  - `TestSettleWhileCommitting`: `Settle` and an edit of the side branch at once, 50 times: either it's `outdated`, or the edit
    begins a new side branch. No version is without a branch or a successor.
  - In `httpapi`: the route once, and signed out.
- [x] **Run them.** They fail. **Write the code.** They pass.
- [x] **Commit:** `Settle files that were edited twice`

### Task 4: The daemon speaks it

**Files:** change `syncengine/server.go`, `cloud/files.go`, `cloud/receive.go`, `server_test.go` and the tests in `cloud`.

**Produces,** in `syncengine`:

```go
const branched = "branched"
type Settling struct { FileID, Keep string; Separate bool; Seen []string }
type Branch struct { ID, Version, Device string }
// NewVersion also has Side bool, Outcome has Branch string, FileChange has Branch string,
// and Remote has Device string and Branches []Branch.
// Server also has:
Settle(ctx context.Context, library string, files []Settling) ([]Outcome, error) // up to maxSettled
const maxSettled = 1000
```

- Every id in a reply goes through `plainID`. A device name is up to 100 letters, or it's `ErrInvalid`.
- A server from before this never says `branches`. That's none.
- `memoryServer` does all of tasks 2 and 3. `memoryFile` gets `main string` and `branches`, and `history` has all versions, with `parent` and `merged`.

- [x] **Write the tests:** `TestReceive`, `TestRepliesAreChecked` and the ones for sending, with the new fields and the new call. `TestMemoryServer`:
  the tables of task 2 again, so that both servers are known to answer alike.
- [x] **Run them.** They fail. **Write the code.** They pass.
- [x] **Commit:** `Tell the server which edits came second`

### Task 5: What a side branch means here

**Files:** create `edits.go` and its test. Change `0007_conflicts.sql`, `agreed.go`, `arrived.go`, `incoming.go`, `outbox.go`, `index.go`.

**Produces:**

```sql
ALTER TABLE files ADD COLUMN branch TEXT NOT NULL DEFAULT ''; -- the side branch that server_version is on

-- The versions of a file that somebody has to choose from. Only for files with side branches.
CREATE TABLE edits (
    folder_id   INTEGER NOT NULL REFERENCES folders (id) ON DELETE CASCADE,
    server_file TEXT NOT NULL,
    branch      TEXT NOT NULL, -- empty for the main line
    version     TEXT NOT NULL,
    device      TEXT NOT NULL,
    PRIMARY KEY (folder_id, server_file, branch)
) STRICT, WITHOUT ROWID;

-- What waited is sent and looked at again, and so is the whole list from the server.
UPDATE files SET waiting = '', retry_at = 0 WHERE waiting IN ('outdated', 'name_taken');
UPDATE incoming SET waiting = '', retry_at = 0, behind = 0 WHERE waiting IN ('outdated', 'name_taken');
UPDATE folders SET heard = 0;
```

```go
// row also has:
Branch string // the side branch that ServerVersion is on
Open   bool   // it's in edits, so nobody has settled it yet. Only read, never saved
func (x index) setEdits(ctx context.Context, tx *sql.Tx, r Remote) error // hear calls it first, for each file that isn't old news
```

**A new file whose path is taken.** `name_taken` with a `FileID` that no other row here has: the row stays `added`, gets that `server_file`, and keeps
`server_version` empty. It goes up again at once, now as an edit with `Side`. So this computer owns the file's id
before there's a side branch, and two rows can never have the same one. When the file here is changed, moved or deleted before that, `apply` empties
`server_file` again, unless it's `sending`.

`decide` gets these on top, after the one for `sending` and `asked`:

| Here | On the server | What to do |
| ---- | ------------- | ---------- |
| `added`, with a `server_file` | Deleted, or at another path | Relabel: it's a plain new file again |
| | Otherwise | Wait, `queued` |
| On a side branch that isn't open anymore | Anything | Relabel without `Branch`. Then the old rules: unchanged is replaced, edited goes up |
| On an open side branch | At another path | Move it, as before |
| | Otherwise | Forget. Settling it brings new news |

- `accepted` takes `branched` too, and sets `Branch` from the answer, also to empty. `savePut` empties it.
- `notSent` asks for an empty `ServerVersion`, where it asked for an empty `ServerFile`.
- `retryAt(Outdated)` is an hour, because now it's only left over from an upload that began before this, or an older server.

- [x] **Write the tests:**
  - `TestDecide`: each row above, with `sending` and `asked` too. `TestDecideEnds`: with `Branch`, `Open` and `added` with a `server_file` in the combinations.
  - `TestCommitted`, `TestNotSent`: `branched`, for a file that was edited, moved or deleted since.
  - `TestEdits`: news with two side branches gives three rows, news without gives none, and old news changes nothing. `Open` is right after each.
  - In `database`: a database from piece 4 with an outdated edit, a taken name, an open upload and a row with `doing`.
  - `TestLookingUpIsQuick`: also the new queries.
- [x] **Run them.** They fail. **Write the code.** They pass.
- [x] **Commit:** `Know which side branch a file is on`

### Task 6: Two edits by themselves

**Files:** change `upload.go`, `sender.go`, `receiver.go`, `receiver_test.go`, `sender_test.go`.

- `newParcel` sets `Side` for each file with a `FileID`. `settle` handles `branched` and the taken path of task 5. `change` sends `Branch` with a delete.

- [x] **Write the tests,** with two or three groups on one `memoryServer`:
  - `TestBothChanged`: both edits are on the server within a round, and each disk keeps its own. More edits on both sides stay on their
    own lines. The same edit on both: no side branch.
  - `TestOutdatedBefore`: an edit that waited since piece 4, with its chunks gone from the bucket: it's sent again.
  - `TestSettled`: after `memoryServer.Settle` for each choice, both disks are the same, and all contents are in the history.
  - `TestEditedWhileSettled`: an edit that's saved before, during and after the news: it's never replaced, and it's on a new side branch.
    If its own side won, it's a plain edit.
  - `TestConnectFull`: the same: nothing sent. Different: a side branch. As in an earlier version: updated, without a question. Only on one side: copied.
  - `TestLostDatabase`: up to date, behind, and on a side branch: no file on disk changes but those that are behind, and no version is made.
  - `TestDeleteTwoEdits`: on either computer, and on both.
  - `TestMoveOnSideBranch`: from each side: the file moves on both, and keeps its contents.
  - `TestClashes`: `Photo.jpg` and `photo.jpg`, é in two ways, and `Photo` with `photo/x.jpg`, from a server that has both, to a disk that can't:
    nothing is lost, it's in `Changes`, and a rename solves it.
- [x] **Run them.** They fail. **Write the code.** They pass, 20 times in a row with `-race`.
- [x] **Commit:** `Send edits that came second by themselves`

### Task 7: Settle and show it

**Files:** create `syncengine/settle.go` and its test. Change `sync.proto`, `group.go`, `engine.go`, `index.go`, `api/sync.go`, `cmd/renao/main.go`,
`cmd/renao/sync.go`, and their tests.

**Produces:**

```go
type Choice string // Mine, Theirs, Both
type Problem string
const (
	Syncing   Problem = "syncing" // the version here isn't one of those on the server yet
	Which     Problem = "which"   // there's more than one other version
	Changed   Problem = "changed" // somebody was faster
)
type Unsettled struct { Path string; Why Problem; Computers []string } // of the other versions, for Which
var ErrNoFolder = errors.New("it isn't in a folder that syncs")
// Settle settles a file, or everything in a folder. computer is only for Theirs. It calls each once for every 1,000 files.
func (g *Group) Settle(ctx context.Context, path string, choice Choice, computer string, each func(settled int, left []Unsettled) error) error
// Unsent also has: Computers []string, where the other versions were made
```

```proto
rpc Settle(SettleRequest) returns (stream SettleResponse);
message SettleRequest { string path = 1; SettleChoice choice = 2; string computer = 3; } // the full path of a file or folder
message SettleResponse { int64 settled = 1; repeated Unsettled unsettled = 2; }
message Unsettled { string path = 1; SettleProblem problem = 2; repeated string computers = 3; }
enum SettleChoice { SETTLE_CHOICE_UNSPECIFIED = 0; SETTLE_CHOICE_MINE = 1; SETTLE_CHOICE_THEIRS = 2; SETTLE_CHOICE_BOTH = 3; }
enum SettleProblem { SETTLE_PROBLEM_UNSPECIFIED = 0; SETTLE_PROBLEM_SYNCING = 1; SETTLE_PROBLEM_WHICH = 2; SETTLE_PROBLEM_CHANGED = 3; }
// FileChange also has:
repeated string computers = 5; // where the other edits were made, if it waits as outdated
```

- `Mine` keeps the row's `server_version`. It has to be in `edits`, and the row has to be `none` or `moved` and not `sending`. Otherwise it's
  `Syncing`, for every choice.
- `Theirs` keeps the only other version, or the one from `computer`, in any capitals. None or several with that name: `Which`.
- It only reads the table and asks the server. The news does the rest.
- A file with two edits is in `Changes` once, as `edited` and `Outdated`, on every computer. `State.Outdated` counts them, and `State.Changes` has them too, as
  the contract says. Count `edits` on its own, not with an `OR`, or SQLite reads all files each second.

```
$ renao changes
/Users/ada/Documents
  edited   Soil report.docx, changed on MacBook Pro too
  edited   Plan.docx, changed on MacBook Pro and iMac too

$ renao settle "Soil report.docx" mine
1 file settled

$ renao settle . theirs
12 files settled
Plan.docx: changed on MacBook Pro and iMac. Say which one: renao settle <file> theirs <computer>
Notes.txt: still syncing. Try again in a moment
List.txt: changed again just now. Look at it once more
```

Without anything to settle: `Nothing to settle`. The command makes the path a full one, as `connect` does, and fails if something is left.

- [x] **Write the tests:**
  - `TestSettleChoices`: each choice on the computer with the side branch, on the one with the main line, and on a third with neither.
    Three versions: `mine` and `both` settle all, `theirs` says `Which`, and with a name it works. Two with the same name: `Which`.
  - `TestSettleSyncing`: edited, sending, and behind the main line. `TestSettleChanged`: the server is ahead of `edits`.
  - `TestSettleFolder`: 2,500 files, with some in each problem. Files beside the folder with a longer name, `Doc` and `Documents`, stay as they are.
  - `TestGroup`, `TestStatusOfFolders`, `TestChanges`: the counts, also for a file with two edits and one more edit on top.
  - In `api` and `cmd/renao`: the exact text above, no folder, signed out, the server away, a bad choice, `computer` with `mine`.
  - In `cmd/daemon`: `TestSettleTwoComputers`: two daemons, both edit, one settles with `renao`, and both have the same.
- [x] **Run them.** They fail. **Write the code.** They pass, and so does `cargo test` in `client/`.
- [x] **Commit:** `Settle two edits with renao settle`

### Task 8: Computers at random

**Files:** `computers_test.go`. Whatever it finds is fixed here, each with a test of its own.

- A third of the seeds have three computers.
- Half of the edits go to a file that another computer has too.
- `settleOne` uses the real choices, picked at random, on a random computer. It only copies to a new name for `name_taken`. The same also
  happens at random in the middle of a run, with crashes and lost answers.
- At the end, as before: the same files everywhere, nothing that nobody wrote, both tables agree with the server, and it comes to rest. New:
  1. `edits` is empty everywhere, and so is each `branch`. The server has no side branches.
  2. **Every content that a look saw and that was uploaded is in the history.** No content disappears from a disk unless the test took it away or
     the server has it.
  3. From each version, `parent` and `merged` lead back to the first, and no version is outside of that.

- [x] **Check the test first:** break each of these for a moment, and it has to fail: `Open` is always false, `Seen` isn't compared, the taken path is adopted
  though another row has it, and `apply` keeps `server_file` after a move.
- [x] **Run it** with 5,000 seeds, and 20 times with `-race`.
- [x] **Commit:** `Test two edits at random on up to three computers`

### Task 9: Try it for real

**Files:** both READMEs, the overview, `4-download.md`, `5-conflicts.md`, `6-cleanup.md`, `docs/ui-features.md`, and a handoff for piece 6.

- [x] **The whole way,** with the real server, Postgres and SeaweedFS, and two daemons. Use a new database and bucket, removed afterwards, another
  port, and daemons with their own socket, database and token store. Jeffrey's server, daemon, keychain and `.env` stay as they are.
  1. Stop one daemon, edit the same file on both, start it: write down how long until both list it. Settle it each way.
  2. Join a folder with 1,000 files the same, 200 different and 100 older ones. Only the 200 are listed, and one command settles them.
  3. `kill -9` both daemons 20 times at random while files are edited on both and settled. Every content is in the history.
  4. Delete one daemon's database while it's behind and has a side branch. No false questions.
  5. Search the logs for links, tokens, keys and a sentence from a file: nothing.
- [x] **On Linux** in Docker: `go test ./...` for the daemon.
- [x] **Measure** idle with an empty folder, and the peak while joining 10,000 different files. Under 15 MB and 75 MB. If not, stop and say so.
- [x] **Update the docs.** Server: the route, the answers and side branches. Daemon: `renao settle`, clutter, what waits, and the numbers. Specs: the status, each
  of [Decisions to check](#decisions-to-check), and in piece 6 that side branches are kept until they're settled. `ui-features.md`: question 3 is answered.
- [x] **Commit:** `Document two edits`
- [ ] **One review of the whole branch,** and fix what it finds. Then ask Jeffrey before pushing.
