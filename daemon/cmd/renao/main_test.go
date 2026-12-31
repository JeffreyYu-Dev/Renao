package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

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
	// These are nil in an older daemon.
	sync      *fakeSync
	history   *fakeHistory
	libraries *fakeLibraries
}

type fakeSync struct {
	daemonv1.UnimplementedSyncServiceServer
	folders []*daemonv1.FolderSync
	paused  bool
	limit   int64
	changes []*daemonv1.ListChangesResponse

	settled   []*daemonv1.SettleResponse
	settleErr error // after those
	asked     *daemonv1.SettleRequest
}

func (f *fakeSync) Settle(req *daemonv1.SettleRequest, stream grpc.ServerStreamingServer[daemonv1.SettleResponse]) error {
	f.asked = req
	for _, part := range f.settled {
		if err := stream.Send(part); err != nil {
			return err
		}
	}
	return f.settleErr
}

func (f *fakeSync) WatchSync(_ *daemonv1.WatchSyncRequest, stream grpc.ServerStreamingServer[daemonv1.WatchSyncResponse]) error {
	if err := stream.Send(&daemonv1.WatchSyncResponse{Folders: f.folders, Paused: f.paused, UploadLimit: f.limit}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return nil
}

func (f *fakeSync) SetPaused(_ context.Context, req *daemonv1.SetPausedRequest) (*daemonv1.SetPausedResponse, error) {
	f.paused = req.GetPaused()
	return &daemonv1.SetPausedResponse{}, nil
}

func (f *fakeSync) SetUploadLimit(_ context.Context, req *daemonv1.SetUploadLimitRequest) (*daemonv1.SetUploadLimitResponse, error) {
	f.limit = req.GetBytesPerSecond()
	return &daemonv1.SetUploadLimitResponse{}, nil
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
	if fake.history != nil {
		daemonv1.RegisterHistoryServiceServer(srv, fake.history)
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
			{Path: "Soil report.docx", Kind: edited, Waiting: daemonv1.WaitReason_WAIT_REASON_OUTDATED, Computers: []string{"MacBook Pro"}},
			{Path: "Plan.docx", Kind: edited, MovedFrom: "Old.docx", Waiting: daemonv1.WaitReason_WAIT_REASON_OUTDATED, Computers: []string{"MacBook Pro", "iMac"}},
			{Path: "List.txt", Kind: edited, Waiting: daemonv1.WaitReason_WAIT_REASON_OUTDATED, Computers: []string{"Mini", "Mini", "iMac", "a\x1b[31m"}},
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
  edited   Soil report.docx, changed on MacBook Pro too
  edited   Plan.docx, from Old.docx, changed on MacBook Pro and iMac too
  edited   List.txt, changed on Mini, iMac and "a\x1b[31m" too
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
	for _, args := range [][]string{nil, {"dance"}, {"login", "myspace"}, {"status", "now"}, {"login", "github", "now"}, {"libraries", "now"}, {"connect"}, {"connect", "a", "b", "c"},
		{"settle"}, {"settle", "a"}, {"settle", "a", "mine", "b", "c"}} {
		if printed, _, err := try(t, &fakeDaemon{}, args...); err == nil {
			t.Errorf("%q worked, and printed %q", args, printed)
		}
	}
}

func TestSettle(t *testing.T) {
	const syncing, which, changed = daemonv1.SettleProblem_SETTLE_PROBLEM_SYNCING, daemonv1.SettleProblem_SETTLE_PROBLEM_WHICH, daemonv1.SettleProblem_SETTLE_PROBLEM_CHANGED
	t.Chdir(t.TempDir())
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	in := func(name string) string { return filepath.Join(here, name) }
	left := func(name string, why daemonv1.SettleProblem, computers ...string) *daemonv1.Unsettled {
		return &daemonv1.Unsettled{Path: name, Problem: why, Computers: computers}
	}
	for what, test := range map[string]struct {
		args  []string
		parts []*daemonv1.SettleResponse
		err   error
		asked *daemonv1.SettleRequest
		want  string
		fails string
	}{
		"one file": {[]string{"Soil report.docx", "mine"}, []*daemonv1.SettleResponse{{Settled: 1}}, nil,
			&daemonv1.SettleRequest{Path: in("Soil report.docx"), Choice: daemonv1.SettleChoice_SETTLE_CHOICE_MINE}, "1 file settled\n", ""},
		"both": {[]string{"/a/../b", "both"}, []*daemonv1.SettleResponse{{Settled: 1000}, {Settled: 204}}, nil,
			&daemonv1.SettleRequest{Path: "/b", Choice: daemonv1.SettleChoice_SETTLE_CHOICE_BOTH}, "1,204 files settled\n", ""},
		"a folder": {[]string{".", "theirs"}, []*daemonv1.SettleResponse{
			{Settled: 5, Unsettled: []*daemonv1.Unsettled{left(in("Plan.docx"), which, "MacBook Pro", "iMac"), left(in("Notes.txt"), syncing)}},
			{Settled: 7, Unsettled: []*daemonv1.Unsettled{left(in("a/List.txt"), changed), left("/else/\x1b.txt", syncing), left(in("..b"), 99)}},
		}, nil, &daemonv1.SettleRequest{Path: here, Choice: daemonv1.SettleChoice_SETTLE_CHOICE_THEIRS}, `12 files settled
Plan.docx: changed on MacBook Pro and iMac. Say which one: renao settle <file> theirs <computer>
Notes.txt: still syncing. Try again in a moment
a/List.txt: changed again just now. Look at it once more
"/else/\x1b.txt": still syncing. Try again in a moment
..b: can't be settled
`, "5 files aren't settled"},
		"no such computer": {[]string{"a", "theirs", "Mini"}, []*daemonv1.SettleResponse{{Unsettled: []*daemonv1.Unsettled{left(in("a"), which, "MacBook Pro")}}}, nil,
			&daemonv1.SettleRequest{Path: in("a"), Choice: daemonv1.SettleChoice_SETTLE_CHOICE_THEIRS, Computer: "Mini"},
			"a: changed on MacBook Pro. Say which one: renao settle <file> theirs <computer>\n", "1 file isn't settled"},
		"two with that name": {[]string{"a", "theirs", "imac"}, []*daemonv1.SettleResponse{{Unsettled: []*daemonv1.Unsettled{left(in("a"), which, "iMac", "Mini", "iMac")}}}, nil,
			&daemonv1.SettleRequest{Path: in("a"), Choice: daemonv1.SettleChoice_SETTLE_CHOICE_THEIRS, Computer: "imac"},
			"a: changed more than once on iMac. Settle it on the computer that has the right one: renao settle <file> mine\n", "1 file isn't settled"},
		"nothing": {[]string{"a", "mine"}, nil, nil, &daemonv1.SettleRequest{Path: in("a"), Choice: daemonv1.SettleChoice_SETTLE_CHOICE_MINE}, "Nothing to settle\n", ""},
		"no folder": {[]string{"a", "mine"}, nil, status.Error(codes.NotFound, "it isn't in a folder that syncs"),
			&daemonv1.SettleRequest{Path: in("a"), Choice: daemonv1.SettleChoice_SETTLE_CHOICE_MINE}, "", "it isn't in a folder that syncs"},
		"signed out": {[]string{"a", "mine"}, nil, status.Error(codes.Unauthenticated, "not signed in"),
			&daemonv1.SettleRequest{Path: in("a"), Choice: daemonv1.SettleChoice_SETTLE_CHOICE_MINE}, "", "not signed in. Sign in with: renao login"},
		"the server goes away": {[]string{"a", "mine"}, []*daemonv1.SettleResponse{{Settled: 1000}}, status.Error(codes.FailedPrecondition, "can't reach the server"),
			&daemonv1.SettleRequest{Path: in("a"), Choice: daemonv1.SettleChoice_SETTLE_CHOICE_MINE}, "1,000 files settled\n", "can't reach the server"},
		"no choice":       {[]string{"a", "yours"}, nil, nil, nil, "", "choose mine, theirs or both"},
		"mine, of others": {[]string{"a", "mine", "iMac"}, nil, nil, nil, "", "a computer is only for theirs"},
	} {
		fake := &fakeSync{settled: test.parts, settleErr: test.err}
		printed, _, err := try(t, &fakeDaemon{sync: fake}, append([]string{"settle"}, test.args...)...)
		fails := ""
		if err != nil {
			fails = err.Error()
		}
		if printed != test.want || fails != test.fails {
			t.Errorf("%s: got %q, %q\nwant %q, %q", what, printed, fails, test.want, test.fails)
		}
		if !proto.Equal(fake.asked, test.asked) {
			t.Errorf("%s: asked %v, want %v", what, fake.asked, test.asked)
		}
	}
	if _, _, err := try(t, &fakeDaemon{}, "settle", "a", "mine"); err == nil || err.Error() != "The daemon is too old for this. Update it." {
		t.Errorf("an older daemon: got %v", err)
	}
}

func TestPauseAndLimit(t *testing.T) {
	fake := &fakeDaemon{sync: &fakeSync{}, sessions: []*daemonv1.Session{signedIn}}
	run := func(want string, args ...string) {
		t.Helper()
		if printed, _, err := try(t, fake, args...); err != nil || printed != want {
			t.Errorf("%v: got %q, %v, want %q", args, printed, err, want)
		}
	}
	run("Paused\n", "pause")
	run("Uploads up to 5.0 MB a second\n", "limit", "5000")
	if !fake.sync.paused || fake.sync.limit != 5_000_000 {
		t.Errorf("got %t and %d", fake.sync.paused, fake.sync.limit)
	}
	run("Signed in as Ada (ada@example.com)\nPaused. Go on with: renao resume\nUploads up to 5.0 MB a second\n", "status")
	run("Syncing goes on\n", "resume")
	run("Uploads are as fast as they can\n", "limit", "off")
	if fake.sync.paused || fake.sync.limit != 0 {
		t.Errorf("got %t and %d", fake.sync.paused, fake.sync.limit)
	}
	for _, limit := range []string{"0", "-1", "fast", "100000001"} {
		if _, _, err := try(t, fake, "limit", limit); err == nil {
			t.Errorf("%s was fine", limit)
		}
	}
}
