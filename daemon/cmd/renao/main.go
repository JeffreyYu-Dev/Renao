// Command renao controls the daemon on this computer.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/socket"
)

const usage = `usage: renao <command>

  login [github|google]  sign in with your browser (github if not given)
  logout                 sign this computer out
  status                 show who is signed in, and how the folders are
  changes                list what has to be uploaded, what was changed on two
                         computers, and what can't be downloaded
  pause                  stop all uploads and downloads on this computer
  resume                 let them go on
  limit <KB>|off         limit how much is uploaded in a second
  libraries              list the libraries in this account
  connect <library> [folder]
                         sync a folder with a library from another computer
                         (~/Renao/<name> if no folder is given)
  settle <file> mine|theirs|both
                         choose, if a file was changed on two computers: keep
                         the one here, the other one, or both as separate files.
                         With a folder, that's for all such files in it
  settle <file> theirs <computer>
                         the same, if there are more than two
  history <file>         list the versions of a file, also of a deleted one
  name <file> <version> <title>
                         give a version a title, or take it away with ""
  deleted                list the deleted files that can still be brought back
  restore <file> [version]
                         bring a deleted file back, or make an old version the
                         newest. That can be undone in the same way

The daemon has to be running. RENAO_SOCKET is where it is, if not in the usual
place.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path, err := socket.Path()
	if err == nil {
		err = run(ctx, os.Args[1:], path, openBrowser, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "renao:", err)
		os.Exit(1)
	}
}

// run runs one command. open shows the person a page.
func run(ctx context.Context, args []string, socketPath string, open func(url string) error, out io.Writer) error {
	conn, err := dial(socketPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	client, libraries := daemonv1.NewSessionServiceClient(conn), daemonv1.NewLibraryServiceClient(conn)

	// Names can have spaces, so these can't be joined like the others.
	if (len(args) == 2 || len(args) == 3) && args[0] == "connect" {
		folder := ""
		if len(args) == 3 {
			folder = args[2]
		}
		return explain(connect(ctx, libraries, args[1], folder, out))
	}
	if (len(args) == 3 || len(args) == 4) && args[0] == "settle" {
		computer := ""
		if len(args) == 4 {
			computer = args[3]
		}
		return explain(settle(ctx, daemonv1.NewSyncServiceClient(conn), args[1], args[2], computer, out))
	}
	history := daemonv1.NewHistoryServiceClient(conn)
	if len(args) == 2 && args[0] == "history" {
		return explain(showHistory(ctx, history, args[1], out))
	}
	if (len(args) == 2 || len(args) == 3) && args[0] == "restore" {
		version := ""
		if len(args) == 3 {
			version = args[2]
		}
		return explain(restore(ctx, history, args[1], version, out))
	}
	if len(args) == 4 && args[0] == "name" {
		return explain(nameVersion(ctx, history, args[1], args[2], args[3], out))
	}
	if len(args) == 2 && args[0] == "limit" {
		return explain(limitUploads(ctx, daemonv1.NewSyncServiceClient(conn), args[1], out))
	}
	switch command := strings.Join(args, " "); command {
	case "login", "login github":
		err = login(ctx, client, daemonv1.Provider_PROVIDER_GITHUB, open, out)
	case "login google":
		err = login(ctx, client, daemonv1.Provider_PROVIDER_GOOGLE, open, out)
	case "logout":
		err = logout(ctx, client, out)
	case "status":
		if err = showStatus(ctx, client, out); err == nil {
			err = showFolders(ctx, daemonv1.NewSyncServiceClient(conn), out)
		}
	case "changes":
		err = showChanges(ctx, daemonv1.NewSyncServiceClient(conn), out)
	case "pause", "resume":
		err = setPaused(ctx, daemonv1.NewSyncServiceClient(conn), command == "pause", out)
	case "deleted":
		err = showDeleted(ctx, history, time.Now(), out)
	case "libraries":
		err = showLibraries(ctx, libraries, out)
	case "help", "-h", "--help":
		fmt.Fprintln(out, usage)
	default:
		return fmt.Errorf("unknown command %q\n\n%s", command, usage)
	}
	return explain(err)
}

func dial(socketPath string) (*grpc.ClientConn, error) {
	// The path can have spaces, so it can't be part of the address.
	return grpc.NewClient("passthrough:///daemon",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socketPath)
		}))
}

// explain turns gRPC errors into something to read.
func explain(err error) error {
	if s, ok := status.FromError(err); ok && err != nil {
		switch s.Code() {
		case codes.Unavailable:
			return errors.New("the daemon isn't running. Start it with: daemon")
		case codes.Unauthenticated:
			return errors.New("not signed in. Sign in with: renao login")
		case codes.Unimplemented:
			return errors.New("The daemon is too old for this. Update it.")
		}
		return errors.New(s.Message())
	}
	if errors.Is(err, io.EOF) {
		return errors.New("the daemon stopped")
	}
	return err
}

func login(ctx context.Context, client daemonv1.SessionServiceClient, provider daemonv1.Provider, open func(string) error, out io.Writer) error {
	started, err := client.StartSignIn(ctx, &daemonv1.StartSignInRequest{Provider: provider})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Sign in with your browser. If it doesn't open, go to:\n%s\n", started.GetUrl())
	if err := open(started.GetUrl()); err != nil {
		slog.Warn("couldn't open the browser", "err", err)
	}

	stream, err := client.WatchSession(ctx, &daemonv1.WatchSessionRequest{})
	if err != nil {
		return err
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			return err
		}
		session := resp.GetSession()
		if session.GetSigningIn() != nil {
			continue
		}
		if err := failure(session.GetFailure()); err != nil {
			return err
		}
		fmt.Fprintln(out, describe(session))
		return nil
	}
}

func failure(f daemonv1.SignInFailure) error {
	switch f {
	case daemonv1.SignInFailure_SIGN_IN_FAILURE_UNSPECIFIED:
		return nil
	case daemonv1.SignInFailure_SIGN_IN_FAILURE_CANCELLED:
		return errors.New("sign-in was cancelled")
	case daemonv1.SignInFailure_SIGN_IN_FAILURE_EMAIL_NOT_VERIFIED:
		return errors.New("verify your email with GitHub or Google first")
	case daemonv1.SignInFailure_SIGN_IN_FAILURE_TIMED_OUT:
		return errors.New("sign-in took too long")
	default:
		return errors.New("sign-in failed. The daemon's log says why")
	}
}

func logout(ctx context.Context, client daemonv1.SessionServiceClient, out io.Writer) error {
	resp, err := client.SignOut(ctx, &daemonv1.SignOutRequest{})
	if err != nil {
		return err
	}
	if resp.GetEndedOnServer() {
		fmt.Fprintln(out, "Signed out")
	} else {
		fmt.Fprintln(out, "Signed out here, but the server couldn't be told")
	}
	return nil
}

func showStatus(ctx context.Context, client daemonv1.SessionServiceClient, out io.Writer) error {
	stream, err := client.WatchSession(ctx, &daemonv1.WatchSessionRequest{})
	if err != nil {
		return err
	}
	resp, err := stream.Recv()
	if err != nil {
		return err
	}
	fmt.Fprintln(out, describe(resp.GetSession()))
	return nil
}

func describe(s *daemonv1.Session) string {
	switch state := s.GetState().(type) {
	case *daemonv1.Session_SignedIn:
		return "Signed in as " + who(state.SignedIn.GetUser())
	case *daemonv1.Session_SignedOut:
		return "Not signed in"
	case *daemonv1.Session_SigningIn:
		return "Waiting for a sign-in in the browser"
	default:
		const unknown = "Can't check who is signed in right now"
		if user := s.GetUnavailable().GetUser(); user != nil {
			return unknown + ". Last time it was " + who(user)
		}
		return unknown
	}
}

func who(u *daemonv1.User) string {
	return fmt.Sprintf("%s (%s)", u.GetName(), u.GetEmail())
}

// openBrowser shows url in the browser.
func openBrowser(url string) error {
	name, args := "xdg-open", []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	return exec.Command(name, args...).Run()
}
