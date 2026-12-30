# The daemon's API, starting with sign-in: plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use
> superpowers:subagent-driven-development or superpowers:executing-plans to
> implement this plan task by task. Tick the boxes as you go.

**Goal:** One background daemon that owns the session, which the app and a `renao`
command control over gRPC.

**Architecture:** `session` tracks who's signed in and knows nothing about gRPC.
`api` translates between it and the contract in `api/renao/daemon/v1`. `cmd/daemon`
connects them next to the sync engine. `client/src/daemon.rs` is the app's only way in.

**Stack:** Go 1.27, grpc-go, protobuf, `protoc`. Rust 2024, tonic 0.14, tokio.

**Spec:** [the design](../specs/2026-12-30-daemon-api-design.md)

## Rules for every task

- Work on the `daemon-api` branch, with one commit per task.
- Don't change `daemon/internal/syncengine`, or anything visible in `client/`.
- Tokens never appear in the API, in logs or in errors sent to a caller.
- No timers or polling, except the two retries in the design.
- macOS and Linux only. Gate the Rust module with `#[cfg(unix)]`.
- Socket paths can be about 100 bytes at most. In tests, make the folder with
  `os.MkdirTemp("/tmp", "renao")`, because `t.TempDir()` is too long on macOS.
- Run Go tests with `-race`.

## Review focus

1. `StartSignIn` returns before the browser is done. The sign-in must go on after
   that call ends. (Tasks 2 and 3)
2. Signing out during a sign-in: it stays signed out. (Task 2)
3. The server is down, gives a 500, or the keychain is locked: `Unavailable`, not
   signed out, and the token is kept. (Task 2)
4. The socket path is an ordinary file: refuse, and don't delete it. (Task 1)
5. Ctrl-C while the app is watching: the daemon stops within a second. (Task 4)

---

### Task 1: The socket

**Files:** create `daemon/internal/socket/socket.go` and `socket_test.go`.

**Produces:**

```go
var ErrInUse = errors.New("another daemon is running")

func Path() (string, error)                    // RENAO_SOCKET, or the default
func Listen(path string) (net.Listener, error) // folder 0700 if new, socket 0600
```

- [x] **Write the tests**
  - `TestPath`: `RENAO_SOCKET=/tmp/x.sock` gives that. Without it, macOS gives
    `$HOME/Library/Application Support/Renao/daemon.sock`. Linux gives
    `$XDG_RUNTIME_DIR/renao/daemon.sock`, or `$HOME/.config/renao/daemon.sock`
    without `XDG_RUNTIME_DIR`. Put the choice in
    `defaultPath(goos, home, runtimeDir string) string` so all three run anywhere.
  - `TestListenIsPrivate`: a new folder is `0700` and the socket is `0600`.
  - `TestListenReplacesLeftover`: a socket file that nothing answers is replaced.
    Make one with `(*net.UnixListener).SetUnlinkOnClose(false)`, then close it.
  - `TestListenInUse`: a second `Listen` gives `ErrInUse`, and the first still
    accepts connections.
  - `TestListenKeepsOtherFiles`: an ordinary file at the path gives an error, and
    its contents are unchanged.
- [x] **Run them, and see them fail:** `cd daemon && go test -race ./internal/socket`
- [x] **Implement it.** Don't change the permissions of a folder that already
  exists, since `RENAO_SOCKET` may point into `/tmp`. If the path is too long, say so.
- [x] **Run them again:** `ok daemon/internal/socket`
- [x] **Commit:** `Add the daemon's local socket`

### Task 2: Who's signed in

**Files:** create `daemon/internal/session/account.go` and `account_test.go`. Change
`login.go` and `session.go`.

**Consumes:** `Client` as it is now, and `newTestClient`, `fakeServer` and
`memoryStore` from `session_test.go`. Add a `loadErr` to `memoryStore` and a `down`
status code to `fakeServer`.

**Produces:**

```go
// login.go and session.go: errors that callers can tell apart.
var ErrCancelled, ErrEmailNotVerified, ErrServerNotTold error

type State int   // SignedOut, SigningIn, SignedIn, Unavailable
type Failure int // NoFailure, Cancelled, EmailNotVerified, TimedOut, OtherFailure

type Status struct {
	State   State
	User    *User   // for SignedIn, and Unavailable if known
	Failure Failure // why the last sign-in didn't finish
}

// Account keeps track of who's signed in. It is safe for concurrent use.
func NewAccount(client *Client) *Account
func (a *Account) StartSignIn(ctx context.Context, provider string) (url string, err error)
func (a *Account) SignOut(ctx context.Context) (endedOnServer bool, err error)
func (a *Account) Watch(ctx context.Context) <-chan Status // closed when ctx or a ends
func (a *Account) AccessToken(ctx context.Context) (string, error)
func (a *Account) Close() // ends any sign-in and every Watch
```

- [x] **Write the tests**
  - `TestAccountSignIn`: a watcher sees `SignedOut`, `SigningIn`, then `SignedIn`
    with `ada@example.com`. Cancel the context given to `StartSignIn` as soon as it
    returns, before the browser answers.
  - `TestAccountSignInFails`: `access_denied` gives `Cancelled`, `unverified_email`
    gives `EmailNotVerified`, `server_error` gives `OtherFailure`. When signed in
    before, the state goes back to `SignedIn` with the same user. The next
    `StartSignIn` clears the failure.
  - `TestAccountSignInTimesOut`: gives `TimedOut`. Make the wait a field, 5 minutes
    by default.
  - `TestAccountSignInAgain`: the second `StartSignIn` cancels the first, whose
    address stops answering. The first never shows up as a failure.
  - `TestAccountSignOut`: true with the server up, false with it down, true when
    already signed out. The error is nil each time, and the store is empty.
  - `TestAccountSignOutDuringSignIn`: ends as `SignedOut` with an empty store, and
    the browser's answer afterwards changes nothing.
  - `TestAccountUnavailable`: with the server down, with a 500, and with `loadErr`,
    the first status is `Unavailable` and the token is still stored. When it works
    again, the watcher gets `SignedIn` without asking.
  - `TestAccountRetriesOnlyWhileWatched`: no requests arrive after the last watcher
    leaves. Make the first wait a field, 5 seconds by default, doubling to 5 minutes.
  - `TestAccountEndedElsewhere`: `AccessToken` gives `ErrSignedOut`, and the
    watcher gets `SignedOut`.
  - `TestAccountSlowWatcher`: a watcher that doesn't read holds nobody up, and then
    reads the newest status.
- [x] **Run them, and see them fail:** `go test -race ./internal/session`
- [x] **Implement it.** Three things the tests can't fully pin down:
  - A sign-in runs in its own goroutine, on a context that belongs to the `Account`.
    `SignIn`'s `open` callback hands the address back to `StartSignIn`.
  - `StartSignIn` and `SignOut` cancel a running sign-in and wait for it to end
    before going on.
  - A check with the server only counts if nothing changed the status meanwhile.
- [x] **Run them again,** with the old ones: `ok daemon/internal/session`
- [x] **Commit:** `Keep track of who's signed in`

### Task 3: The contract and the API

**Files:** create `api/renao/daemon/v1/session.proto`, `api/generate.sh`,
`daemon/internal/api/api.go`, `session.go` and `session_test.go`. Generate
`daemon/internal/api/daemonv1/`. Change `daemon/go.mod`.

**Consumes:** `session.Status` and the constants from Task 2.

**Produces:**

```go
package api

type Session interface {
	StartSignIn(ctx context.Context, provider string) (string, error)
	SignOut(ctx context.Context) (bool, error)
	Watch(ctx context.Context) <-chan session.Status
}

func NewServer(s Session) *grpc.Server
```

- [x] **Write the contract.** Copy it from the design, and add
  `option go_package = "daemon/internal/api/daemonv1";`. `generate.sh` works from any
  folder, stops on errors, and calls `protoc` with `module=daemon` for both Go plugins.
- [x] **Generate:** `./api/generate.sh && cd daemon && go build ./...`. Running it
  twice changes nothing.
- [x] **Write the tests,** with a fake `Session` and real gRPC over a socket
  - `TestStartSignIn`: GitHub and Google reach the fake as `github` and `google`, and
    its address comes back. An unspecified or unknown provider is `InvalidArgument`
    and never reaches it.
  - `TestSignOut`: `ended_on_server` is passed on, true and false.
  - `TestWatchSession`: each `State` and `Failure` arrives as its own value, in order.
    The fake's context ends when the caller leaves.
  - `TestErrorsStayInside`: a fake error of `secret-token` arrives as `Internal`
    without those words.
  - `TestPanic`: a panic in a call, and one in a stream, arrive as `Internal`. The
    next call works.
- [x] **Run them, and see them fail:** `go test -race ./internal/api`
- [x] **Implement it.** `api.go` has `NewServer` and the panic and error handling
  that every service shares. `session.go` has only the session calls.
- [x] **Run them again:** `ok daemon/internal/api`
- [x] **Commit:** `Add the daemon's gRPC API for sign-in`

### Task 4: The two programs

**Files:** rewrite `daemon/cmd/daemon/main.go`. Create `daemon/cmd/daemon/main_test.go`,
`daemon/cmd/renao/main.go` and `main_test.go`.

**Consumes:** `socket.Path`, `socket.Listen`, `session.NewAccount`, `api.NewServer`.

**Produces:** `daemon`, which takes no commands, and
`renao login [github|google]`, `renao logout` and `renao status`.

- [x] **Write the tests**
  - Daemon, through `run(ctx, cfg config.Config, store session.Store, socketPath string) error`:
    - `TestMissingFolder`: with a sync folder that doesn't exist, `WatchSession`
      still answers.
    - `TestStopsWhileWatched`: with a stream open, cancelling `ctx` makes `run`
      return nil within a second. The socket file is gone.
    - `TestAlreadyRunning`: a second `run` gives `socket.ErrInUse`.
  - `renao`, through
    `run(ctx, args []string, socketPath string, open func(string) error, out io.Writer) error`,
    against a fake service:
    - `TestLogin`: opens the address it was given, then prints
      `Signed in as Ada (ada@example.com)`. A cancelled sign-in is an error that says so.
    - `TestStatus`: prints that same line, or `Not signed in`, or that it can't check.
    - `TestNotRunning`: the error is `the daemon isn't running. Start it with: daemon`.
- [x] **Run them, and see them fail:** `go test -race ./cmd/...`
- [x] **Implement them**
  - `daemon` listens first, so a second one stops at once. It runs the engine in a
    goroutine and logs its error. It stops with `Stop`, because `GracefulStop` waits
    for watchers. `daemon login` gives an error that names `renao login`.
  - `openBrowser` moves to `cmd/renao`, and still prints the address too.
  - `renao` connects with a dialer (`grpc.WithContextDialer`), because the macOS path
    has a space in it.
- [x] **Run everything:** `go vet ./... && go test -race ./...`
- [x] **Commit:** `Run the API in the daemon, and add the renao command`

### Task 5: The app's side

**Files:** create `client/src/daemon.rs` and `client/build.rs`. Change
`client/Cargo.toml`, `client/Cargo.lock` and `client/src/main.rs` (the `mod` line only).

**Consumes:** `api/renao/daemon/v1/session.proto`, and the socket paths in Task 1.

**Produces:**

```rust
pub enum Provider { GitHub, Google }
pub struct User { pub id: String, pub name: String, pub email: String }
pub enum State { NotRunning, SignedOut, SigningIn, SignedIn(User), Unavailable(Option<User>) }
pub enum Failure { Cancelled, EmailNotVerified, TimedOut, Other }
pub struct Session { pub state: State, pub failure: Option<Failure> }
pub enum Error { NotRunning, Failed }

pub fn socket_path() -> Option<PathBuf>;

impl Daemon {
    pub fn new(socket: PathBuf) -> Self; // starts nothing
    pub async fn start_sign_in(&self, provider: Provider) -> Result<String, Error>;
    pub async fn sign_out(&self) -> Result<bool, Error>;
    pub fn watch(&self) -> tokio::sync::watch::Receiver<Option<Session>>; // None until known
}
```

- [x] **Set up the build.** Dependencies: `tonic` without default features, plus
  `codegen` and `channel`; `tonic-prost`, `prost`, `tokio`, `hyper-util` and `tower`,
  with only the features used. `tonic-prost-build` is a build dependency. `build.rs`
  does nothing off Unix, and puts `#[cfg(test)]` on the generated server, which only
  the tests use. Check: `cargo build --locked` has no new warnings.
- [x] **Write the tests** in `daemon.rs`, with a fake server in a short `/tmp` folder
  - `socket_path_matches_the_daemon`: the same cases as `TestPath` in Task 1.
  - `reads_every_state`: each state and failure becomes its Rust value.
  - `signs_in_and_out`: the address and the result come back.
  - `daemon_comes_back`: no daemon gives `NotRunning`. Starting it gives `SignedIn`,
    stopping it gives `NotRunning`, and starting it again gives `SignedIn`.
  - `stops_when_nobody_watches`: dropping the receiver ends the stream on the server.
  - `works_outside_tokio`: the calls finish on GPUI's executor, or any that isn't tokio's.
- [x] **Run them, and see them fail:** `cd client && cargo test daemon::`
- [x] **Implement it.** One thread with a `current_thread` runtime, started by the
  first call. Results come back over `tokio::sync` channels, which work with any
  executor. The first retry wait is a field, 1 second by default, doubling to 30.
  Put `#[allow(dead_code)]` on the `mod` line, with a comment that the sign-in screen
  will use it.
- [x] **Run everything:** `cargo test`. All the interface tests still pass.
- [x] **Commit:** `Let the app talk to the daemon`

### Task 6: Measure, document, and try it for real

**Files:** create `daemon/README.md`. Change `CLAUDE.md`.

- [x] **Measure** a release build (`go build -ldflags="-s -w"`) on an empty folder,
  with a `WatchSession` open: `footprint <pid>`, and `ps -o time=` a minute apart.
  Expected: under 15 MB, and the same CPU time. If not, stop and report it.
- [x] **Measure the app** as in the design. Expected: still about 93 MB, with 55 MB
  of it `IOSurface`.
- [x] **Write `daemon/README.md`:** running both programs, the settings with
  `RENAO_SOCKET`, the parts and their rules, "Add something to the API" with the five
  steps from the design, the numbers, and how to measure them again.
- [x] **Add to `CLAUDE.md`,** after the introduction: a short "The app and the daemon"
  section. All contact goes through `api/`, file watching is the daemon's core,
  everything else is a feature beside it, and `daemon/README.md` has the steps. Add
  `daemon.rs` to the table of UI code, and `protoc` to "Checking it".
- [ ] **Try it for real** with the local server and keychain: `renao status`,
  `login`, `status`, `logout`. Then stop the server and run `status`. The person has to
  finish the sign-in in their own browser. Done so far: `status`, and `login` as far as
  GitHub's page, then cancelled.
- [x] **Commit:** `Document the daemon and its API`
