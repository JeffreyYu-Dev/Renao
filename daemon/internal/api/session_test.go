package api

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"daemon/internal/api/daemonv1"
	"daemon/internal/session"
)

// fakeSession answers with whatever the test sets.
type fakeSession struct {
	provider string // what StartSignIn was asked for
	ended    bool
	err      error
	panics   bool
	statuses []session.Status
	left     chan struct{} // closed when a watcher is gone
	name     string
	picture  []byte
}

func (f *fakeSession) SetName(_ context.Context, name string) error {
	f.name = name
	return f.err
}

func (f *fakeSession) SetPicture(_ context.Context, picture []byte) error {
	f.picture = picture
	return f.err
}

func (f *fakeSession) Picture(context.Context) ([]byte, error) { return f.picture, f.err }

func (f *fakeSession) StartSignIn(provider string) (string, error) {
	if f.panics {
		panic("secret-token")
	}
	f.provider = provider
	return "https://example.com/" + provider, f.err
}

func (f *fakeSession) SignOut(context.Context) (bool, error) { return f.ended, f.err }

func (f *fakeSession) Watch(ctx context.Context) <-chan session.Status {
	if f.panics {
		panic("secret-token")
	}
	statuses := make(chan session.Status)
	go func() {
		defer close(statuses)
		for _, s := range f.statuses {
			statuses <- s
		}
		<-ctx.Done()
		close(f.left)
	}()
	return statuses
}

// connect serves fake on a real socket and returns a client for it.
func connect(t *testing.T, fake *fakeSession) daemonv1.SessionServiceClient {
	t.Helper()
	return daemonv1.NewSessionServiceClient(dial(t, fake, &fakeFolders{}, nil))
}

// dial serves the fakes on a real socket and connects to it.
func dial(t *testing.T, fake *fakeSession, folders Folders, sync Sync) *grpc.ClientConn {
	t.Helper()
	return dialAll(t, fake, folders, sync, nil, nil)
}

func dialAll(t *testing.T, fake *fakeSession, folders Folders, sync Sync, history History, libraries Libraries) *grpc.ClientConn {
	t.Helper()
	fake.left = make(chan struct{})
	return dialServer(t, NewServer(fake, folders, sync, history, libraries, nil))
}

func dialServer(t *testing.T, srv *grpc.Server) *grpc.ClientConn {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "renao") // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "daemon.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("unix:"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestProfile(t *testing.T) {
	fake := &fakeSession{}
	client := connect(t, fake)
	if _, err := client.SetName(t.Context(), &daemonv1.SetNameRequest{Name: "Ada"}); err != nil || fake.name != "Ada" {
		t.Errorf("set %q, %v", fake.name, err)
	}
	picture := strings.Repeat("p", 1<<20) // the biggest there can be
	if _, err := client.SetPicture(t.Context(), &daemonv1.SetPictureRequest{Image: []byte(picture)}); err != nil {
		t.Fatal(err)
	}
	if got, err := client.GetPicture(t.Context(), &daemonv1.GetPictureRequest{}); err != nil || string(got.GetImage()) != picture {
		t.Errorf("got %d bytes, %v", len(got.GetImage()), err)
	}
}

func TestStartSignIn(t *testing.T) {
	for _, test := range []struct {
		provider daemonv1.Provider
		want     string
		code     codes.Code
	}{
		{daemonv1.Provider_PROVIDER_GITHUB, "github", codes.OK},
		{daemonv1.Provider_PROVIDER_GOOGLE, "google", codes.OK},
		{daemonv1.Provider_PROVIDER_UNSPECIFIED, "", codes.InvalidArgument},
		{daemonv1.Provider(99), "", codes.InvalidArgument},
	} {
		fake := &fakeSession{}
		resp, err := connect(t, fake).StartSignIn(t.Context(), &daemonv1.StartSignInRequest{Provider: test.provider})
		if got := status.Code(err); got != test.code || fake.provider != test.want {
			t.Errorf("%v: got %v and asked for %q, want %v and %q", test.provider, got, fake.provider, test.code, test.want)
		}
		if err == nil && resp.GetUrl() != "https://example.com/"+test.want {
			t.Errorf("%v: url = %q", test.provider, resp.GetUrl())
		}
	}
}

func TestSignOut(t *testing.T) {
	for _, ended := range []bool{true, false} {
		resp, err := connect(t, &fakeSession{ended: ended}).SignOut(t.Context(), &daemonv1.SignOutRequest{})
		if err != nil || resp.GetEndedOnServer() != ended {
			t.Errorf("got %v, %v, want %t", resp, err, ended)
		}
	}
}

func TestWatchSession(t *testing.T) {
	ada := session.User{ID: "1", Name: "Ada", Email: "ada@example.com", Picture: "p", OwnPicture: true}
	user := &daemonv1.User{Id: "1", Name: "Ada", Email: "ada@example.com", Picture: "p", OwnPicture: true}
	signedOut := &daemonv1.Session_SignedOut{SignedOut: &daemonv1.SignedOut{}}
	tests := []struct {
		status session.Status
		want   *daemonv1.Session
	}{
		{session.Status{State: session.SignedOut}, &daemonv1.Session{State: signedOut}},
		{session.Status{State: session.SigningIn}, &daemonv1.Session{
			State: &daemonv1.Session_SigningIn{SigningIn: &daemonv1.SigningIn{}},
		}},
		{session.Status{State: session.SignedIn, User: ada}, &daemonv1.Session{
			State: &daemonv1.Session_SignedIn{SignedIn: &daemonv1.SignedIn{User: user}},
		}},
		{session.Status{State: session.Unavailable}, &daemonv1.Session{
			State: &daemonv1.Session_Unavailable{Unavailable: &daemonv1.Unavailable{}},
		}},
		{session.Status{State: session.Unavailable, User: ada}, &daemonv1.Session{
			State: &daemonv1.Session_Unavailable{Unavailable: &daemonv1.Unavailable{User: user}},
		}},
		{session.Status{State: session.SignedOut, Failure: session.Cancelled}, &daemonv1.Session{
			State: signedOut, Failure: daemonv1.SignInFailure_SIGN_IN_FAILURE_CANCELLED,
		}},
		{session.Status{State: session.SignedOut, Failure: session.EmailNotVerified}, &daemonv1.Session{
			State: signedOut, Failure: daemonv1.SignInFailure_SIGN_IN_FAILURE_EMAIL_NOT_VERIFIED,
		}},
		{session.Status{State: session.SignedOut, Failure: session.TimedOut}, &daemonv1.Session{
			State: signedOut, Failure: daemonv1.SignInFailure_SIGN_IN_FAILURE_TIMED_OUT,
		}},
		{session.Status{State: session.SignedOut, Failure: session.OtherFailure}, &daemonv1.Session{
			State: signedOut, Failure: daemonv1.SignInFailure_SIGN_IN_FAILURE_OTHER,
		}},
	}
	fake := &fakeSession{}
	for _, test := range tests {
		fake.statuses = append(fake.statuses, test.status)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream, err := connect(t, fake).WatchSession(ctx, &daemonv1.WatchSessionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range tests {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(resp.GetSession(), test.want) {
			t.Errorf("%+v: got %v, want %v", test.status, resp.GetSession(), test.want)
		}
	}

	cancel()
	select {
	case <-fake.left:
	case <-time.After(5 * time.Second):
		t.Error("the caller left, but Watch goes on")
	}
}

func TestErrorsStayInside(t *testing.T) {
	client := connect(t, &fakeSession{err: errors.New("secret-token")})
	_, err := client.SignOut(t.Context(), &daemonv1.SignOutRequest{})
	wantInternal(t, err)
	_, err = client.StartSignIn(t.Context(), &daemonv1.StartSignInRequest{Provider: daemonv1.Provider_PROVIDER_GITHUB})
	wantInternal(t, err)
}

func TestPanic(t *testing.T) {
	client := connect(t, &fakeSession{panics: true})
	_, err := client.StartSignIn(t.Context(), &daemonv1.StartSignInRequest{Provider: daemonv1.Provider_PROVIDER_GITHUB})
	wantInternal(t, err)

	stream, err := client.WatchSession(t.Context(), &daemonv1.WatchSessionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	wantInternal(t, err)

	if _, err := client.SignOut(t.Context(), &daemonv1.SignOutRequest{}); err != nil {
		t.Errorf("the next call: %v", err)
	}
}

func wantInternal(t *testing.T, err error) {
	t.Helper()
	if status.Code(err) != codes.Internal || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("got %v, want an internal error without the details", err)
	}
}
