# Libraries and keys: plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development
> (recommended) or superpowers:executing-plans to implement this plan task by task. Steps use
> checkboxes (`- [ ]`) for tracking.

**Goal:** Each chosen folder belongs to an account and has a library on the server, a second computer can
connect its own folder to that library, and each computer can get the library's key.

**Architecture:** The server gets two packages: `keys` wraps library keys with the master key, and `libraries`
stores them and checks who may use them. In the daemon, `folders` keeps the user and library of each folder,
`cloud` talks to the server, and `cmd/daemon` connects them with the session. Nothing is uploaded yet.

**Stack:** Go 1.27, Postgres, SQLite, grpc-go. One new dependency in the daemon: `github.com/zeebo/blake3`.

**Spec:** [Piece 2](../specs/2026-12-30-file-sync/2-libraries-and-keys.md) and the
[overview](../specs/2026-12-30-file-sync/README.md)

## Decisions to check

The spec leaves these open, or they add something to it.

1. **The app changes a little, but nothing new can be seen.** The app hears who is signed in and which folders
   there are separately, in any order. So when Bo signs in after Ada, it could take Ada's folders for Bo's and
   skip the setup steps. The daemon now says whose folders they are, and the app waits for the right ones.
   (Task 4)
2. **`POST /libraries` also has the user's id,** and the server refuses if somebody else is signed in. Otherwise
   a change of account at the wrong moment could make Ada's library in Bo's account.
3. **`renao connect` can take a folder that's already chosen.** That's likely, because the setup steps ask for
   folders. The folder then leaves its own library, and its list of files starts anew. Files on disk aren't touched.
4. **Libraries can't be deleted yet.** One that no folder uses any more stays in `renao libraries`. The spec has no
   route for it, and it belongs with piece 6.
5. **`renao connect` refuses a folder inside or around another chosen one.** Choosing such folders in the app
   works as before.
6. **The server doesn't start without `MASTER_KEY`,** or with another one than before. Whoever loses it loses
   every file, so the README says to keep a copy apart from the database backups.
7. **Nothing syncs while nobody is signed in,** `RENAO_SYNC_FOLDER` included. Without the server, the last user's
   folders go on. After this update, nothing syncs until the first sign-in is confirmed.

Not now: the key service, the alarm and credentials that can't delete (all needed before real people's files go
in), and renaming a library from the daemon. Only the server's route for that is built.

## Rules for every task

- Work on a new branch, `libraries-and-keys`, from `main`, which has piece 1. One commit for each task. This plan
  is in the first one.
- The test comes first, and has to fail for the right reason before the code is written.
- In the daemon: the core imports no feature, features don't import each other, and only `cmd/daemon` connects
  them. Only `internal/api`, `cmd/renao` and `daemon.rs` know about gRPC.
- Keys, tokens and `MASTER_KEY` never go in a log, an error or the daemon's API. A library's key is never on disk
  in the daemon.
- Someone else's library is "not found", never "not allowed".
- Never change a migration that exists. SQLite has one connection: finish reading rows before the next query.
- Nothing visible changes in `client/`.
- Run in `daemon/`: `go vet ./... && go test -race ./...`
- Run in `server/`: `go vet ./... && TEST_DATABASE_URL=postgres://renao:renao@localhost:5432/renao go test ./...`.
  Without that variable the Postgres tests are skipped, which doesn't count as passing.

## Review focus

1. Bo signs in right after Ada signed out: Bo gets the setup steps, and never sees Ada's folders. (Task 4)
2. Somebody else signs in while a library is being made: it doesn't end up in their account. (Tasks 2 and 5)
3. A library is called `../.ssh` or `a/b`: its folder is never made outside `~/Renao`. (Task 6)
4. A folder's name has a line break, isn't valid text or is `/`: it still gets a library. (Task 5)
5. `MASTER_KEY` is another one than before: the server stops with a clear message, and doesn't wrap new keys with
   it. (Task 2)

## Files

| File | Does |
| ---- | ---- |
| `server/internal/keys/keys.go` | Makes, wraps and unwraps keys |
| `server/internal/libraries/libraries.go` | Libraries, and who may use them |
| `server/internal/database/migrations/0003_libraries.sql` | The table |
| `server/internal/httpapi/libraries.go` | The routes |
| `daemon/internal/database/migrations/0004_accounts.sql` | User and library of each folder |
| `daemon/internal/folders/folders.go`, `connect.go` | The list of whoever is signed in, and connecting |
| `daemon/internal/chunks/keys.go` | The two keys made from a library's key. Piece 3 adds the rest |
| `daemon/internal/cloud/cloud.go`, `keeper.go` | Calls to the server, and keeping libraries and keys ready |
| `api/renao/daemon/v1/libraries.proto`, `daemon/internal/api/libraries.go` | The contract |
| `daemon/cmd/renao/libraries.go` | `renao libraries` and `renao connect` |

Also changed: both `config.go`, both `main.go`, `httpapi.go`, `.env.example`, `folders.proto`, `api/api.go`,
`api/folders.go`, `client/src/daemon.rs`, `client/src/sign_in.rs`, and the tests beside each.

---

### Task 1: Wrapping keys

**Files:** create `server/internal/keys/keys.go`, `keys_test.go`. Change `server/internal/config/config.go`, its test and
`.env.example`.

**Produces:**

```go
var ErrCantOpen = errors.New("the key can't be opened")

func New() []byte // 32 random bytes

type Wrapper interface { // as in the spec
	Wrap(ctx context.Context, library uuid.UUID, key []byte) ([]byte, error)
	Unwrap(ctx context.Context, library uuid.UUID, wrapped []byte) ([]byte, error)
}

func NewLocal(master []byte) (*Local, error) // a Wrapper. Refuses anything but 32 bytes

// in config.Config
MasterKey []byte // MASTER_KEY, 64 hex characters
```

- `Local` is AES-256-GCM from the standard library, `cipher.NewGCMWithRandomNonce`. The library's 16 id bytes are the
  additional data, so a wrapped key only opens for its own library.
- Wrapped is one byte for the format, now `1`, and then what `Seal` returns.
- `.env.example`: say what it's for, `openssl rand -hex 32`, and that losing or changing it loses every file.

- [ ] **Write the tests:**
  - `TestWrap`: what's wrapped for a library opens for it. Wrapping twice gives different bytes, and neither has the
    key in it.
  - `TestDoesntOpen`: `ErrCantOpen` for another library's id, another master key, each single byte changed, an empty
    value and format `2`.
  - `TestNewLocal`: 0, 16, 31 and 33 bytes are refused.
  - `config`: a good key becomes 32 bytes. Missing, `"secret"` and 62 characters are errors that name `MASTER_KEY` and
    don't repeat its value. Add it to `setAll` and to `TestLoadReportsEveryProblem`.
- [ ] **Run them.** They fail to build. **Write the code.** They pass.
- [ ] **Commit:** `Wrap library keys with a master key`

### Task 2: Libraries on the server

**Files:** create `server/internal/libraries/libraries.go`, `libraries_test.go`, `migrations/0003_libraries.sql`,
`httpapi/libraries.go`, `httpapi/libraries_test.go`. Change `httpapi/httpapi.go`, `newTestServer` and
`cmd/server/main.go`.

**Uses:** `keys.New`, `keys.Wrapper`, `keys.NewLocal`.

**Produces:**

```go
type Library struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

var ErrNotFound, ErrInvalidName, ErrInvalidID error

func NewService(db *pgxpool.Pool, wrapper keys.Wrapper) *Service
func (s *Service) List(ctx context.Context, user uuid.UUID) ([]Library, error) // by name, then age
func (s *Service) Make(ctx context.Context, user, id uuid.UUID, name string) (Library, error)
func (s *Service) Rename(ctx context.Context, user, id uuid.UUID, name string) (Library, error)
func (s *Service) Key(ctx context.Context, user, id uuid.UUID) ([]byte, error)
func (s *Service) CheckMasterKey(ctx context.Context) error // opens the newest key, if there's one
```

The migration is the spec's `CREATE TABLE libraries`, with `CREATE INDEX libraries_owner_id ON libraries (owner_id)`.

| Route | Body | Answer |
| ----- | ---- | ------ |
| `GET /libraries` | | `{"libraries": [...]}`, `[]` if there are none |
| `POST /libraries` | `{"id", "user_id", "name"}` | 200 and the library, also the second time |
| `PATCH /libraries/:id` | `{"name"}` | 200 and the library |
| `GET /libraries/:id/key` | | 200 and `{"key": "<base64>"}` |

- Who may use a library is one SQL condition, `mayUse`, with the user as `$1`. Every query has it, so sharing later
  changes only that.
- `Make` with an id that exists returns that library as it is, with its old name and key. If it's somebody else's:
  `ErrNotFound`. Two at once make one.
- A name is trimmed and has 1 to 255 characters without control characters. It may have `/`. The nil id is refused.
- 404 for `ErrNotFound` and for an id that isn't a UUID, 400 for a bad name, body or nil id, 409 if `user_id` isn't
  who is signed in. A key that doesn't open is a 500, and its log line has the library's id only.
- `main.go` calls `CheckMasterKey` after migrating. If it fails: `MASTER_KEY isn't the one that was used before`.

- [ ] **Write the tests** in `libraries`:
  - `TestMakeTwice`: one row, the same key, the first name. Also 10 at once.
  - `TestSomebodyElses`: `Make`, `Rename` and `Key` are `ErrNotFound`, and `List` is empty.
  - `TestMovedKey`: `UPDATE` puts one library's `wrapped_key` in another's row: `Key` fails with `keys.ErrCantOpen`.
  - `TestNames`: `" Documents "` is trimmed, 255 × `é` works, and `""`, `"  "`, `"a\nb"` and 256 × `a` are refused.
  - `TestCheckMasterKey`: fine without libraries and with the same key, an error with another one.
  - `TestDeleteUser`: Postgres refuses to delete a user who has a library.
- [ ] **Write the tests** in `httpapi`, with `ts.email` for the second person:
  - `TestLibraries`: make, list, rename, get the key. It's 32 bytes and the same twice, with `Cache-Control: no-store`.
  - `TestSomebodyElsesLibrary`: all four routes. 404 where there's an id, and an empty list.
  - `TestLibraryForSomebodyElse`: another `user_id` gives 409 and makes nothing.
  - `TestLibrariesNeedSignIn`: each route is 401 without a token.
  - `TestKeysStayOutOfTheLog`: set `gin.DefaultWriter` and slog's default to a buffer, use every route, and break one key
    so that it fails. The buffer isn't empty, and has no key or master key, raw, in hex or in base64.
- [ ] **Run them.** They fail. **Write the code.** They pass.
- [ ] **Commit:** `Add libraries and their keys to the server`

### Task 3: Folders belong to an account

**Files:** create `daemon/internal/database/migrations/0004_accounts.sql`. Change `folders/folders.go`,
`cmd/daemon/main.go`, `api/folders.go`, and the tests of all three and of `database`.

**The migration.** Dropping `folders` empties `files` too, because of `ON DELETE CASCADE`, and foreign keys can't be
turned off in a transaction. So both tables are built anew, in this order:

1. `new_folders`, as `folders` is now but with the columns below. Copy the rows with their ids. Copy the number in
   `sqlite_sequence` too, so that ids are never used twice.
2. `new_files`, the same as `files`, but referring to `new_folders`. Copy the rows.
3. Drop `files`, then `folders`. Rename both new ones. SQLite changes the reference by itself.
4. Make the indexes `files_changed` and `files_added` again.

```sql
    user_id    TEXT NOT NULL DEFAULT '',   -- empty until somebody signs in
    library_id TEXT,                       -- none in a folder that syncs as part of another
    on_server  INTEGER NOT NULL DEFAULT 0, -- the server has that library
    UNIQUE (user_id, path),
    UNIQUE (user_id, library_id)

-- Who has chosen their folders, even if none.
CREATE TABLE chose_folders (user_id TEXT PRIMARY KEY) STRICT, WITHOUT ROWID;
```

**Produces:**

```go
type Folder struct {
	ID           int64
	Path, Marker string
	Library      string // its id, or empty
	OnServer     bool
}
func (f Folder) Name() string // for its library

type Status struct {
	User    string // empty if nobody is signed in
	Folders []Folder
	Chosen  bool
}

var ErrNobody = errors.New("nobody is signed in")

func Open(ctx context.Context, db *sql.DB, first ...string) (*Folders, error) // as the last user
func (f *Folders) SetUser(id string) error                 // "" is nobody
func (f *Folders) MadeLibrary(library string) error        // it's on the server now

// in cmd/daemon
func follow(statuses <-chan session.Status, setUser func(id string) error)
```

- `SetUser` saves the user as `user` in `settings`. The first one ever also gets the folders with an empty `user_id`,
  and the old `folders_chosen` moves to `chose_folders`. If saving fails, nobody's folders sync.
- `Set` and `save` only touch the current user's rows. `Set` is `ErrNobody` without one, which the API answers with
  `FailedPrecondition`.
- `first` counts for each user who hasn't chosen. Making missing markers moves from `Open` to loading a user.
- `save` gives a new `uuid.New()` to each of `Roots()` that has a marker but no library, before the server hears of it.
  Folders inside others get none. One that had a library before it was inside another keeps it.
- `Name` is the last part of the path. Control characters become spaces, invalid text becomes `�`, and it's trimmed.
  If nothing or `/` is left: `Files`.
- `follow`: `SignedIn` sets the user and `SignedOut` sets nobody. `Unavailable` and `SigningIn` change nothing, so a
  computer without internet goes on. `roots` now builds each `syncengine.Folder` by hand, without the library, so
  that an engine doesn't restart when its library is ready.

- [ ] **Write the tests:**
  - `database`, `TestFoldersSurviveAccounts`: apply only the first three migrations, add two folders with files and
    delete a third with the highest id. Then open it. Folders, markers, ids and all files are there, deleting a folder
    still deletes its files, both indexes exist, and a new folder doesn't get the deleted one's id.
  - `folders`:
    - `TestTwoAccounts`: Ada chooses `a`, Bo has none and `Chosen` is false. Bo chooses `a` and `b`. Back to Ada: only `a`,
      with the same id and library as before, which isn't Bo's.
    - `TestFirstAccountGetsOldFolders`: the second one doesn't.
    - `TestNobody`: no folders, `Set` is `ErrNobody`, and after a restart it's still nobody.
    - `TestLastUserAfterRestart`: their folders are there right after `Open`.
    - `TestCantSaveUser`: with a closed database, the status is nobody's.
    - `TestLibraryIDs`: kept after a restart and when other folders change, none for a folder inside another, one when the
      outer folder goes, and none without a marker. `MadeLibrary` survives a restart.
    - `TestName`: `/a/Documents`, `/a/b\nc`, `/a/bad\xff` and `/`.
    - Existing tests call `SetUser("ada")` first.
  - `cmd/daemon`: `TestFollow` with each state. `TestSyncsChosenFolders` also signs in Bo, and the changes of Ada's files
    are gone from the list until Ada is back.
- [ ] **Run them.** They fail. **Write the code.** They pass.
- [ ] **Commit:** `Give each account its own folders`

### Task 4: The app waits for the right folders

**Files:** change `api/renao/daemon/v1/folders.proto`, `daemon/internal/api/folders.go` and its test,
`client/src/daemon.rs`, `client/src/sign_in.rs`, `client/src/tests.rs`. Run `api/generate.sh`.

```proto
message WatchFoldersResponse {
  // Of whoever is signed in.
  repeated string paths = 1;
  // They have set their folders on this computer, even if to none.
  bool chosen = 2;
  // Whose folders these are. Empty if nobody is signed in. An older daemon leaves it out.
  optional string user_id = 3;
}
```

- `Folders` in `daemon.rs` gets `pub user: Option<String>`. In `go_on`, `SignedIn(user)` only goes on once the folders'
  user is `None`, as from an older daemon, or that user. Otherwise it waits on the sign-in screen, as it does now until the
  first folders arrive.

- [ ] **Write the tests:**
  - `api`: `user_id` is sent, and is there but empty for nobody.
  - `client/src/tests.rs`: Ada is signed in and has chosen, signs out, and Bo signs in. Before Bo's folders arrive, the
    sign-in screen stays. With `chosen: false` come the setup steps, and with `true` Home. The same if the folders arrive
    first. `user: None` works as before.
- [ ] **Run them.** They fail. **Write the code.** Then all of `cargo test` passes, and pictures of the sign-in and
  setup screens are the same as before.
- [ ] **Commit:** `Tell the app whose folders they are`

### Task 5: The daemon makes libraries and gets keys

**Files:** create `daemon/internal/chunks/keys.go`, `keys_test.go`, `daemon/internal/cloud/cloud.go`, `cloud_test.go`,
`keeper.go`, `keeper_test.go`. Change `cmd/daemon/main.go` and its test, `go.mod`.

**Uses:** the routes of task 2, and `Folder`, `Status` and `MadeLibrary` of task 3.

**Produces:**

```go
// in chunks
type Keys struct{ Naming, Encryption [32]byte }
func DeriveKeys(library []byte) (Keys, error) // refuses anything but 32 bytes

// in cloud
type Tokens interface{ AccessToken(ctx context.Context) (string, error) }
type Library struct{ ID, Name string }
var ErrSignedOut, ErrNotFound, ErrSomebodyElse error // 401, 404, 409

func New(server *url.URL, tokens Tokens) *Client
func (c *Client) Libraries(ctx context.Context) ([]Library, error)
func (c *Client) MakeLibrary(ctx context.Context, user string, library Library) error
func (c *Client) LibraryKey(ctx context.Context, library string) ([]byte, error)

type Wanted struct {
	User     string
	Library  Library
	OnServer bool
}
func NewKeeper(client *Client) *Keeper
// Run keeps a key for whichever libraries came last, until the channel closes.
func (k *Keeper) Run(ctx context.Context, wanted <-chan []Wanted, made func(library string) error)
func (k *Keeper) Keys(library string) (chunks.Keys, bool)
```

- `DeriveKeys` uses `blake3.DeriveKey`. The contexts are `renao 2026-12-30 chunk names` and
  `renao 2026-12-30 chunk encryption`. They can never change, or nobody can read their files.
- `Keeper.Run` works like `Group.Run`: one goroutine for each library, stopped when it isn't wanted any more, and its
  key is forgotten. `OnServer` doesn't count as a difference, so `made` doesn't restart it.
- Each one: `MakeLibrary` and `made` unless it's `OnServer`, then `LibraryKey`. If anything fails, it logs that with
  the library's id, and starts over after 5 s, then twice as long each time, up to 5 min. The first wait is a field, for
  tests.
- Requests time out after 15 s, and replies are read up to 1 MB. Errors have the method, path and status, never the body.
- `cmd/daemon` wants the library of each of `Roots()` that has one. Making and connecting happen beside syncing, and
  never hold it up.

- [ ] **Write the tests:**
  - `chunks`: the two keys differ, are the same every time, and match values written in the test. Work those out with
    another BLAKE3, `b3sum --derive-key` in a container, not with this code. 31 bytes are refused.
  - `cloud`: each call sends the token, path and body the server expects. 401, 404, 409 and 500 give the right errors. A
    reply that isn't JSON is an error without its contents.
  - `keeper`, with a fake server:
    - `TestMakesOnce`: the first reply gets lost. It's sent again with the same id, and `made` is called.
    - `TestServerComesBack`: 503 three times, then keys.
    - `TestOneStuck`: one library is always 404, and the others get their keys.
    - `TestForgetsKeys`: a library that's no longer wanted has no key.
    - `TestSomebodyElse`: a 409 makes nothing, and `made` isn't called.
  - `cmd/daemon`, with a fake server that has users, libraries and keys:
    - `TestSecondComputer`: two daemons with their own databases, on one account. The first chooses a folder, the
      second has its row set to that library: both end up with equal `Keys`.
    - `TestSwitchingAccounts`: Ada's library never shows up at Bo's, and Ada's key is forgotten.
    - `TestOddFolderNames`: a line break and invalid text (the latter on Linux only) still get a library.
    - `TestKeysStayOutOfTheLog`: slog into a buffer through all of the above. No key or token, raw, in hex or in base64.
- [ ] **Run them.** They fail. **Write the code.** They pass 5 times in a row: `go test -race -count 5 ./internal/cloud ./cmd/daemon`
- [ ] **Commit:** `Make a library for each folder, and get its key`

### Task 6: `renao libraries` and `renao connect`

**Files:** create `api/renao/daemon/v1/libraries.proto`, `daemon/internal/api/libraries.go`, `libraries_test.go`,
`folders/connect.go`, `connect_test.go`, `cmd/renao/libraries.go`, `libraries_test.go`. Change `folders.Open`, `api/api.go`,
`config/config.go`, both `main.go`. Run `api/generate.sh`.

```proto
service LibraryService {
  // The libraries in this account. It asks the server.
  rpc ListLibraries(ListLibrariesRequest) returns (ListLibrariesResponse);
  // Syncs a folder on this computer with a library that exists.
  rpc ConnectLibrary(ConnectLibraryRequest) returns (ConnectLibraryResponse);
}

message Library {
  string id = 1;
  string name = 2;
  // Its folder on this computer, or empty.
  string folder = 3;
}
message ListLibrariesRequest {}
message ListLibrariesResponse { repeated Library libraries = 1; }

message ConnectLibraryRequest {
  string library_id = 1;
  // The full path. If empty, a folder with the library's name is made in ~/Renao.
  string folder = 2;
}
message ConnectLibraryResponse {
  string folder = 1;
  // If there is one, nothing changed.
  ConnectProblem problem = 2;
  // The folder that's in the way, for OVERLAPS and ALREADY_HERE.
  string other_folder = 3;
}
enum ConnectProblem {
  CONNECT_PROBLEM_UNSPECIFIED = 0;
  CONNECT_PROBLEM_NOT_FOUND = 1;
  CONNECT_PROBLEM_CANT_OPEN = 2;
  // It's inside or around a folder that syncs.
  CONNECT_PROBLEM_OVERLAPS = 3;
  // Another folder on this computer has this library.
  CONNECT_PROBLEM_ALREADY_HERE = 4;
  // The library's name can't be a folder's name, so one has to be given.
  CONNECT_PROBLEM_NEEDS_FOLDER = 5;
}
```

**Produces:**

```go
// in folders. base is where Connect makes folders, from config.Config.Base, ~/Renao.
func Open(ctx context.Context, db *sql.DB, base string, first ...string) (*Folders, error)
func (f *Folders) Current() Status
// Connect returns the folder. An empty path makes one in base.
func (f *Folders) Connect(library, name, path string) (string, error)

type OverlapError struct{ Path, Other string }
type AlreadyHereError struct{ Folder string }
var ErrNeedsFolder error

// in api
type Libraries interface{ Libraries(ctx context.Context) ([]cloud.Library, error) }
func NewServer(s Session, f Folders, y Sync, l Libraries) *grpc.Server
```

- **`Connect`, in this order:** nobody signed in, already here, overlaps, then make the folder, open it, make the marker and
  save. So nothing is made on disk if it's refused. The same library and folder again changes nothing.
- A folder that's already chosen gets a new row at the same position, so its list of files starts anew. Connecting counts
  as choosing, and sets `on_server`.
- For a folder in `base`, `/` and control characters in the name become `-`. An empty name, `.` and `..` are
  `ErrNeedsFolder`. A given folder has to exist.
- `ConnectLibrary` gets the name from the server's list. If the id isn't in it, that's `NOT_FOUND`.
- Signed out is `Unauthenticated`. Any other trouble with the server is logged, and answered with `FailedPrecondition`
  and `can't reach the server`. Not `Unavailable`, which means that the daemon isn't running.
- `renao connect` takes a name or an id, and makes a relative folder absolute. Names go through `printable`.

```
$ renao libraries
Documents  0b0e4b0a-6c1f-4e57-9d0e-1c1b7a2f3d4e  /Users/ada/Documents
Projects   7f3a9c52-2f0b-4c8e-8a55-90d1e2c3b4a5  not on this computer

$ renao connect Projects
Projects syncs with /Users/ada/Renao/Projects
```

| When | It says |
| ---- | ------- |
| No libraries | `No libraries yet. Choose a folder in the app` |
| Not signed in | `not signed in. Sign in with: renao login` |
| No such library | `there's no library "Projekts". See: renao libraries` |
| Two with that name | `2 libraries are called "Documents". Use the id. See: renao libraries` |
| Can't open | `can't open /x` |
| Overlaps | `/a/b is inside or around /a, which already syncs` |
| Already here | `Projects already syncs with /a` |
| Needs a folder | `choose a folder for it: renao connect <library> <folder>` |
| An older daemon | `The daemon is too old for this. Update it.` |

- [ ] **Write the tests:**
  - `folders`: `TestConnect` for a new, a chosen and a default folder: marker, library, `OnServer`, position, and no old
    files. `TestConnectRefuses` for each error: the list and the disk stay as they were. `TestConnectNames`: `a/b` is
    `base/a-b`, and `..`, `.` and `""` are refused.
  - `api`: both calls over a socket with fakes, each problem, signed out, and a server error whose details don't show.
  - `renao`: the exact text above, for each row. A name with spaces, a relative folder, and wrong numbers of arguments.
  - `cmd/daemon`: `TestSecondComputer` now connects through the API.
- [ ] **Run them.** They fail. **Write the code.** They pass.
- [ ] **Commit:** `Connect a folder to a library with renao`

### Task 7: Try it for real

**Files:** `daemon/README.md`, `server/README.md`, the spec's `README.md` and `2-libraries-and-keys.md`.

- [ ] **The whole way,** with the real server and Postgres. Use a new database in the development Postgres, removed
  afterwards, another port, and daemons with their own socket, database and token store. The owner's server, daemon,
  keychain and `.env` stay as they are.
  1. Two people, and two computers for the first one. Choose a folder on one, and connect it on the other.
  2. Both computers have the same keys. The other person sees nothing of it.
  3. Stop the server, choose a folder, and start it again: the library appears by itself.
  4. Start the server with another `MASTER_KEY`: it refuses.
  5. Dump the database: no library key is in it, in hex or base64.
- [ ] **An old database:** copy one made by the daemon from `main`, with 100,000 files, and open it with the new one.
  Nothing is lost. Note how long it takes.
- [ ] **On Linux** in Docker: `go test ./...` for the daemon.
- [ ] **Measure** memory and CPU in an idle minute, as the README says. Idle has to stay under 15 MB. If it doesn't, stop
  and say so.
- [ ] **Update the docs.** Server: routes, layout, `MASTER_KEY` and keeping a copy of it. Daemon: parts, the two commands,
  accounts, `RENAO_SYNC_FOLDER`, the numbers. Spec: the status, `user_id` in `POST /libraries`, and connecting a chosen folder.
- [ ] **Commit:** `Document libraries and keys`
