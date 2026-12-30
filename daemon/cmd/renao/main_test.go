package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"daemon/internal/api/daemonv1"
)

const page = "https://example.com/sign-in"

var (
	signedOut = &daemonv1.Session{State: &daemonv1.Session_SignedOut{SignedOut: &daemonv1.SignedOut{}}}
	signingIn = &daemonv1.Session{State: &daemonv1.Session_SigningIn{SigningIn: &daemonv1.SigningIn{}}}
	ada       = &daemonv1.User{Id: "1", Name: "Ada", Email: "ada@example.com"}
	signedIn  = &daemonv1.Session{State: &daemonv1.Session_SignedIn{SignedIn: &daemonv1.SignedIn{User: ada}}}
	cancelled = &daemonv1.Session{
		State:   signedOut.State,
		Failure: daemonv1.SignInFailure_SIGN_IN_FAILURE_CANCELLED,
	}
	unavailable = &daemonv1.Session{State: &daemonv1.Session_Unavailable{Unavailable: &daemonv1.Unavailable{}}}
	lastAda     = &daemonv1.Session{State: &daemonv1.Session_Unavailable{Unavailable: &daemonv1.Unavailable{User: ada}}}
)

// fakeDaemon sends its sessions to whoever watches.
type fakeDaemon struct {
	daemonv1.UnimplementedSessionServiceServer
	provider daemonv1.Provider
	ended    bool
	sessions []*daemonv1.Session
}

func (f *fakeDaemon) StartSignIn(_ context.Context, req *daemonv1.StartSignInRequest) (*daemonv1.StartSignInResponse, error) {
	f.provider = req.GetProvider()
	return &daemonv1.StartSignInResponse{Url: page}, nil
}

func (f *fakeDaemon) SignOut(context.Context, *daemonv1.SignOutRequest) (*daemonv1.SignOutResponse, error) {
	return &daemonv1.SignOutResponse{EndedOnServer: f.ended}, nil
}

func (f *fakeDaemon) WatchSession(_ *daemonv1.WatchSessionRequest, stream grpc.ServerStreamingServer[daemonv1.WatchSessionResponse]) error {
	for _, s := range f.sessions {
		if err := stream.Send(&daemonv1.WatchSessionResponse{Session: s}); err != nil {
			return err
		}
	}
	<-stream.Context().Done()
	return nil
}

// socketPath returns a path with a space in it, like the real one on macOS.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "renao test") // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "daemon.sock")
}

// try runs renao against fake, and returns what it printed and opened.
func try(t *testing.T, fake *fakeDaemon, args ...string) (printed, opened string, err error) {
	t.Helper()
	path := socketPath(t)
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	daemonv1.RegisterSessionServiceServer(srv, fake)
	go srv.Serve(l)
	t.Cleanup(srv.Stop)

	var out strings.Builder
	err = run(t.Context(), args, path, func(url string) error { opened = url; return nil }, &out)
	return out.String(), opened, err
}

func TestLogin(t *testing.T) {
	for _, test := range []struct {
		args []string
		want daemonv1.Provider
	}{
		{[]string{"login"}, daemonv1.Provider_PROVIDER_GITHUB},
		{[]string{"login", "github"}, daemonv1.Provider_PROVIDER_GITHUB},
		{[]string{"login", "google"}, daemonv1.Provider_PROVIDER_GOOGLE},
	} {
		fake := &fakeDaemon{sessions: []*daemonv1.Session{signingIn, signedIn}}
		printed, opened, err := try(t, fake, test.args...)
		if err != nil {
			t.Fatal(err)
		}
		if fake.provider != test.want || opened != page {
			t.Errorf("%q: used %v and opened %q", test.args, fake.provider, opened)
		}
		if !strings.Contains(printed, page) || !strings.HasSuffix(printed, "\nSigned in as Ada (ada@example.com)\n") {
			t.Errorf("%q: printed %q", test.args, printed)
		}
	}
}

func TestLoginCancelled(t *testing.T) {
	_, _, err := try(t, &fakeDaemon{sessions: []*daemonv1.Session{signingIn, cancelled}}, "login")
	if err == nil || err.Error() != "sign-in was cancelled" {
		t.Errorf("got %v", err)
	}
}

func TestStatus(t *testing.T) {
	for _, test := range []struct {
		session *daemonv1.Session
		want    string
	}{
		{signedIn, "Signed in as Ada (ada@example.com)\n"},
		{signedOut, "Not signed in\n"},
		{cancelled, "Not signed in\n"},
		{signingIn, "Waiting for a sign-in in the browser\n"},
		{unavailable, "Can't check who is signed in right now\n"},
		{lastAda, "Can't check who is signed in right now. Last time it was Ada (ada@example.com)\n"},
	} {
		printed, _, err := try(t, &fakeDaemon{sessions: []*daemonv1.Session{test.session}}, "status")
		if err != nil || printed != test.want {
			t.Errorf("%v: got %q, %v, want %q", test.session, printed, err, test.want)
		}
	}
}

func TestLogout(t *testing.T) {
	for ended, want := range map[bool]string{
		true:  "Signed out\n",
		false: "Signed out here, but the server couldn't be told\n",
	} {
		printed, _, err := try(t, &fakeDaemon{ended: ended}, "logout")
		if err != nil || printed != want {
			t.Errorf("got %q, %v, want %q", printed, err, want)
		}
	}
}

func TestNotRunning(t *testing.T) {
	path := socketPath(t)
	for _, command := range []string{"login", "status", "logout"} {
		err := run(t.Context(), []string{command}, path, nil, &strings.Builder{})
		if err == nil || err.Error() != "the daemon isn't running. Start it with: daemon" {
			t.Errorf("%s: got %v", command, err)
		}
	}
}

func TestBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"dance"}, {"login", "myspace"}, {"status", "now"}, {"login", "github", "now"}} {
		if printed, _, err := try(t, &fakeDaemon{}, args...); err == nil {
			t.Errorf("%q worked, and printed %q", args, printed)
		}
	}
}
