# The daemon's API, starting with sign-in

Approved 2026-12-30, with file watching as the daemon's core and everything else as
features around it.

## Why

The daemon should work like Docker Engine: it runs in the background, and the app
controls it. Today every `daemon` command is its own process that handles tokens
itself, so there is nothing for the app to connect to. The parts should be easy to
change or replace, and use little memory and CPU.

## Goals

- The daemon is for watching and syncing files. Everything else, sign-in included,
  is a feature around that, and can't get in its way.
- One daemon that owns the session. The app and the command line both ask it.
- A gRPC API that covers sign-in only.
- Each part can be replaced without changing the others.
- The daemon does nothing while nothing happens.
- Instructions for adding to the API, for people and for coding agents.

Not now:

- **The app's sign-in screen.** It asks for an email and password, and the daemon
  signs in with GitHub or Google. It needs a Figma design first. Nothing anyone
  can see in the app changes in this work.
- File watching itself. It gets built later, and `syncengine` doesn't change here.
- Sync status, pausing, folders, or anything else in the API.
- Starting the daemon by itself, when the computer or the app starts.
- Windows. The socket would become a named pipe, in `socket.go` and `daemon.rs`.

This would be a failure if tokens reached the app, or if changing a screen meant
changing the daemon.

## Approaches

1. **One daemon with separate parts (picked).** One owner for the session, and one
   program to start and update. A crash in sync also stops sign-in until the
   daemon is started again.
2. Two background programs, for sign-in and for sync. Sync would have to ask the
   other one for tokens. An empty Go program idles at about 4 MB, as much as the
   whole daemon does today. It was fine to pick this if it were easier, but it
   isn't: it adds a second API, between the two, just to pass tokens.
3. The app owns sign-in and hands tokens to the daemon. Access tokens last 15
   minutes, so sync would stop soon after the app closes.

A feature gets its own process only if it's heavy or likely to crash, such as
indexing files for search. The daemon starts it when needed, and the app still
talks only to the daemon.

There must be one owner because each refresh replaces the refresh token. Using one
that was replaced more than 30 seconds ago ends the session.

gRPC was chosen over plain HTTP, which is lighter, for its generated Go and Rust
code and its live updates.

## Parts

```
app ────────┐
            ├─ gRPC, local socket ─→ daemon ─┬─ api
renao login ┘                                ├─ session ─→ server
                                             └─ syncengine (the core)
```

| Part                         | Does                                              | Doesn't know about     |
| ---------------------------- | ------------------------------------------------- | ---------------------- |
| `api/renao/daemon/v1/`       | The contract, as `.proto` files                   | Go, Rust               |
| `daemon/cmd/daemon`          | Starts the parts and connects them. No commands   |                        |
| `daemon/cmd/renao`           | `login`, `logout` and `status`, over the API      | `session`, tokens      |
| `daemon/internal/api`        | Turns calls into `session` calls, and back        | HTTP, keychain, sync   |
| `daemon/internal/api/daemonv1` | Generated Go                                    |                        |
| `daemon/internal/socket`     | Where the socket is, listening and connecting     | gRPC                   |
| `daemon/internal/session`    | Tokens, the keychain, the server, who's signed in | gRPC                   |
| `daemon/internal/syncengine` | Watches the folder                                | gRPC, `session`        |
| `client/src/daemon.rs`       | The app's only way to the daemon                  | Screens                |

`syncengine` is the core. Each feature is a package of its own, with a service in
the contract and a file in `internal/api`. `session` is the first.

Rules that keep them replaceable:

- `internal/api` declares the small interface it needs, and `session` fits it.
  `api` uses `session`'s plain types, never the other way round. `cmd/daemon`
  creates both.
- The core doesn't import features, and features don't import each other.
- A feature that fails is logged, and file watching goes on. `internal/api` also
  catches panics in calls, so a bug in a call can't stop the daemon.
- Generated types stay in `internal/api`, `cmd/renao` and `daemon.rs`. Screens use
  the plain Rust types that `daemon.rs` defines.
- When sync needs the server, it takes something with
  `AccessToken(ctx) (string, error)`. It doesn't import `session`.

## The contract

```proto
syntax = "proto3";
package renao.daemon.v1;

service SessionService {
  // Returns the page to open in the browser. How it went arrives in WatchSession.
  rpc StartSignIn(StartSignInRequest) returns (StartSignInResponse);
  rpc SignOut(SignOutRequest) returns (SignOutResponse);
  // Checks with the server, sends the session, then sends it again on each change.
  rpc WatchSession(WatchSessionRequest) returns (stream WatchSessionResponse);
}

enum Provider { PROVIDER_UNSPECIFIED = 0; PROVIDER_GITHUB = 1; PROVIDER_GOOGLE = 2; }

message StartSignInRequest { Provider provider = 1; }
message StartSignInResponse { string url = 1; }

message SignOutRequest {}
// False if the server couldn't be told. This computer is signed out either way.
message SignOutResponse { bool ended_on_server = 1; }

message WatchSessionRequest {}
message WatchSessionResponse { Session session = 1; }

message Session {
  oneof state {
    SignedOut signed_out = 1;
    SigningIn signing_in = 2;
    SignedIn signed_in = 3;
    Unavailable unavailable = 4;
  }
  // Why the last sign-in didn't finish. Cleared by the next one, and by signing
  // out.
  SignInFailure failure = 5;
}

message SignedOut {}
message SigningIn {}
message SignedIn { User user = 1; }
// The server or keychain can't be reached. Has the user if they were known.
message Unavailable { User user = 1; }

message User { string id = 1; string name = 2; string email = 3; }

enum SignInFailure {
  SIGN_IN_FAILURE_UNSPECIFIED = 0; // it didn't fail
  SIGN_IN_FAILURE_CANCELLED = 1;
  SIGN_IN_FAILURE_EMAIL_NOT_VERIFIED = 2;
  SIGN_IN_FAILURE_TIMED_OUT = 3;
  SIGN_IN_FAILURE_OTHER = 4;
}
```

The API sends facts, and whoever shows them picks the words. Tokens are never in
it. Add fields and calls freely, but never reuse or renumber them. A change that
would break an older app goes in `v2`.

## How it behaves

- **Sign-in:** the daemon returns the page's address and waits for the browser, for
  up to 5 minutes as now. The caller opens the browser. Starting again cancels the
  sign-in before it. If one fails, the session goes back to what it was, with the
  reason in `failure`.
- **Sign-out:** works offline, as now. Signing out twice is fine. It also cancels a
  sign-in that's under way.
- **Watching:** the first message comes after the check with the server, or at once
  during a sign-in. While the state is `Unavailable` and someone is watching, the
  daemon tries again after 5 seconds, then waits twice as long each time, up to 5
  minutes. Otherwise it has no timers.
- **Signed out from another device:** noticed when someone starts watching or the
  token is next refreshed.
- **A missing sync folder** is logged, and sign-in keeps working. Today it stops
  the daemon.
- **Errors:** an unknown provider is `INVALID_ARGUMENT`. Anything unexpected is
  `INTERNAL`, with the details in the daemon's log only.

## The socket

A Unix socket, so nothing listens on the network for the API.

- macOS: `~/Library/Application Support/Renao/daemon.sock`
- Linux: `$XDG_RUNTIME_DIR/renao/daemon.sock`, or `~/.config/renao/daemon.sock`
  without it
- `RENAO_SOCKET` replaces either one

The folder is `0700` and the socket `0600`, so only this user can connect. If
another daemon answers on the socket, the new one stops and says so. If nothing
answers, the old socket file is removed.

## The app's side

`daemon.rs` has `start_sign_in`, `sign_out` and `watch`, and its own `Session`
type. That type has one more state, `NotRunning`, for when the daemon can't be
reached. It then tries again after 1 second, waiting twice as long each time, up
to 30 seconds.

The Rust gRPC library, `tonic`, needs the `tokio` runtime, which GPUI doesn't use.
`daemon.rs` runs it on one background thread and passes results to GPUI over a
channel. The thread starts with the first call, so it costs nothing until the
sign-in screen uses it. Until then only tests use this file.

## Generated code

`api/generate.sh` makes the Go code with `protoc`, and it's committed. The Rust code
is made by `client/build.rs` while building, so building the app needs `protoc`.

## Memory and CPU

Measured on 2026-12-30 with `footprint` on macOS, idle:

| Program                                | Memory | Of that, the window's pixels |
| -------------------------------------- | ------ | ---------------------------- |
| Daemon, watching an empty folder       | 4 MB   |                              |
| App, release build, 1360 × 860 window  | 93 MB  | 55 MB                        |

The hope was about 50 MB for everything. The window's pixels alone take more than
that, and they grow with the window, so the targets leave them out:

- Daemon with gRPC: under 15 MB.
- App without the window's pixels: about 38 MB now, and this work adds nothing
  until a screen uses the daemon.
- Together: about 50 MB, plus the window's pixels.
- No CPU time in an idle minute, with something watching the session.

Measure before and after, and write the numbers in the README. If the daemon
misses, say so before going on.

## Tests

- `session`: each state change, using the fake server that's already in its tests.
- `api`: real gRPC over a temporary socket, with a fake session. Covers the first
  message, changes, errors, panics, and that tokens never appear.
- `socket`: permissions, a leftover file, and a second daemon.
- `daemon.rs`: against a fake daemon, including one that stops and comes back.
- By hand: `renao login`, `status` and `logout` against the local server.

## Documentation

- `daemon/README.md`: how to run it, the parts and rules above, the memory
  numbers, and the steps for adding to the API:
  1. Change the `.proto`, then run `api/generate.sh`.
  2. Put the feature in its own package, without gRPC.
  3. Translate it in `internal/api`, and connect it in `cmd/daemon`.
  4. Add it to `daemon.rs` with plain types, then to the app, Figma first.
  5. Test each layer, and measure memory again.
- `CLAUDE.md`: a short section that links there and says all contact between the
  app and the daemon goes through this API.

## Smaller choices

- `daemon` loses its commands. `daemon run` becomes `daemon`, and `daemon login`
  becomes `renao login`.
- The daemon has to be started by hand for now.
- macOS and Linux only for now.
- The app's side is built and tested now, but not connected to a screen.
- Building the app needs `protoc`.
