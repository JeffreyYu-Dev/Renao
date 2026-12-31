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
	// Both are nil in an older daemon.
	sync      *fakeSync
	libraries *fakeLibraries
}

type fakeSync struct {
	daemonv1.UnimplementedSyncServiceServer
	folders []*daemonv1.FolderSync
	changes []*daemonv1.ListChangesResponse
}

func (f *fakeSync) WatchSync(_ *daemonv1.WatchSyncRequest, stream grpc.ServerStreamingServer[daemonv1.WatchSyncResponse]) error {
	if err := stream.Send(&daemonv1.WatchSyncResponse{Folders: f.folders}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return nil
}

func (f *fakeSync) ListChanges(_ *daemonv1.ListChangesRequest, stream grpc.ServerStreamingServer[daemonv1.ListChangesResponse]) error {
	for _, part := range f.changes {
		if err := stream.Send(part); err != nil {
			return err
		}
	}
	return nil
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
	if fake.sync != nil {
		daemonv1.RegisterSyncServiceServer(srv, fake.sync)
	}
	if fake.libraries != nil {
		daemonv1.RegisterLibraryServiceServer(srv, fake.libraries)
	}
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

func TestStatusOfFolders(t *testing.T) {
	const (
		looking  = daemonv1.FolderPhase_FOLDER_PHASE_LOOKING
		watching = daemonv1.FolderPhase_FOLDER_PHASE_WATCHING
		away     = daemonv1.FolderPhase_FOLDER_PHASE_AWAY
	)
	fake := &fakeDaemon{sessions: []*daemonv1.Session{signedIn}, sync: &fakeSync{folders: []*daemonv1.FolderSync{
		{Path: "/Users/ada/Documents", Phase: watching, Changes: 3, Skipped: 2},
		{Path: "/Users/ada/Projects", Phase: watching, Unreadable: 1},
		{Path: "/Users/ada/Desktop", Phase: watching, Changes: 1, Skipped: 1, Unreadable: 2},
		{Path: "/Users/ada/Work", Phase: watching, Changes: 5, Outdated: 1, NameTaken: 1},
		{Path: "/Users/ada/Archive", Phase: watching, Changes: 2, Failing: 2, Skipped: 1},
		{Path: "/Users/ada/Shared", Phase: watching, Changes: 6, Outdated: 2, NameTaken: 3, Failing: 1},
		{Path: "/Users/ada/Films", Phase: watching, ToDownload: 1204, ToDownloadBytes: 3_200_000_000, NotDownloaded: 2},
		{Path: "/Users/ada/Books", Phase: watching, Changes: 1500, Failing: 1, ToDownload: 1, ToDownloadBytes: 12_000, Skipped: 1},
		{Path: "/Users/ada/Drafts", Phase: watching, NotDownloaded: 1},
		{Path: "/Volumes/USB/Photos", Phase: away, Changes: 5, ToDownload: 1},
		{Path: "/Users/ada/Music", Phase: looking},
	}}}
	const want = `Signed in as Ada (ada@example.com)
/Users/ada/Documents: 3 changes to upload, 2 not synced
/Users/ada/Projects: nothing to upload, 1 folder can't be read
/Users/ada/Desktop: 1 change to upload, 1 not synced, 2 folders can't be read
/Users/ada/Work: 3 changes to upload, 1 changed elsewhere too, 1 with a name that's taken
/Users/ada/Archive: nothing to upload, 2 can't be uploaded, 1 not synced
/Users/ada/Shared: nothing to upload, 2 changed elsewhere too, 3 with a name that's taken, 1 can't be uploaded
/Users/ada/Films: nothing to upload, 1,204 files to download (3.2 GB), 2 can't be downloaded
/Users/ada/Books: 1,499 changes to upload, 1 can't be uploaded, 1 file to download (12 KB), 1 not synced
/Users/ada/Drafts: nothing to upload, 1 can't be downloaded
/Volumes/USB/Photos: not connected
/Users/ada/Music: looking for changes
`
	if printed, _, err := try(t, fake, "status"); err != nil || printed != want {
		t.Errorf("got %q, %v, want %q", printed, err, want)
	}
}

func TestSizes(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 bytes", 1: "1 byte", 999: "999 bytes", 1000: "1.0 KB", 9_949: "9.9 KB", 9_950: "10 KB", 12_499: "12 KB", 999_499: "999 KB",
		999_500: "1.0 MB", 3_200_000_000: "3.2 GB", 1_500_000_000_000: "1.5 TB", 5_000_000_000_000_000: "5,000 TB",
	} {
		if got := size(n); got != want {
			t.Errorf("%d: got %q, want %q", n, got, want)
		}
	}
}

func TestChanges(t *testing.T) {
	const (
		added    = daemonv1.ChangeKind_CHANGE_KIND_ADDED
		edited   = daemonv1.ChangeKind_CHANGE_KIND_EDITED
		moved    = daemonv1.ChangeKind_CHANGE_KIND_MOVED
		deleted  = daemonv1.ChangeKind_CHANGE_KIND_DELETED
		download = daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD
	)
	fake := &fakeDaemon{sync: &fakeSync{changes: []*daemonv1.ListChangesResponse{
		{Folder: "/a", Changes: []*daemonv1.FileChange{{Path: "notes/plan.txt", Kind: added}, {Path: "b.txt", Kind: moved, MovedFrom: "old/b.txt"}}},
		{Folder: "/a", Changes: []*daemonv1.FileChange{{Path: "c", Kind: edited}}},
		{Folder: "/a", Changes: []*daemonv1.FileChange{
			{Path: "report.docx", Kind: edited, Waiting: daemonv1.WaitReason_WAIT_REASON_OUTDATED},
			{Path: "photo.jpg", Kind: moved, MovedFrom: "x.jpg", Waiting: daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN},
			{Path: "1", Kind: added, Waiting: daemonv1.WaitReason_WAIT_REASON_UNREADABLE},
			{Path: "2", Kind: added, Waiting: daemonv1.WaitReason_WAIT_REASON_TOO_LARGE},
			{Path: "3", Kind: added, Waiting: daemonv1.WaitReason_WAIT_REASON_FAILING},
			{Path: "4", Kind: added, Waiting: 99}, // from a newer daemon
			{Path: "Videos/trip.mov", Kind: download, Waiting: daemonv1.WaitReason_WAIT_REASON_NO_ROOM},
			{Path: "notes/a.txt", Kind: download, Waiting: daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN},
			{Path: "5", Kind: download, Waiting: daemonv1.WaitReason_WAIT_REASON_UNWRITABLE},
			{Path: "6", Kind: download, Waiting: daemonv1.WaitReason_WAIT_REASON_FAILING},
		}},
		{Folder: "/b c", Changes: []*daemonv1.FileChange{{Path: "tricky\n\x1b[31m", Kind: deleted}}},
	}}}
	const want = `/a
  added    notes/plan.txt
  moved    b.txt, from old/b.txt
  edited   c
  edited   report.docx, changed elsewhere too
  moved    photo.jpg, from x.jpg, the name is taken
  added    1, can't be read
  added    2, too large
  added    3, sending fails
  added    4
  download Videos/trip.mov, no room on this computer
  download notes/a.txt, the name is taken
  download 5, can't be saved here
  download 6, downloading fails
/b c
  deleted  "tricky\n\x1b[31m"
`
	if printed, _, err := try(t, fake, "changes"); err != nil || printed != want {
		t.Errorf("got %q, %v, want %q", printed, err, want)
	}
	if printed, _, err := try(t, &fakeDaemon{sync: &fakeSync{}}, "changes"); err != nil || printed != "Nothing is waiting\n" {
		t.Errorf("without changes: got %q, %v", printed, err)
	}
	_, _, err := try(t, &fakeDaemon{}, "changes")
	if err == nil || err.Error() != "The daemon is too old for this. Update it." {
		t.Errorf("an older daemon: got %v", err)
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
	for _, args := range [][]string{nil, {"dance"}, {"login", "myspace"}, {"status", "now"}, {"login", "github", "now"}, {"libraries", "now"}, {"connect"}, {"connect", "a", "b", "c"}} {
		if printed, _, err := try(t, &fakeDaemon{}, args...); err == nil {
			t.Errorf("%q worked, and printed %q", args, printed)
		}
	}
}
