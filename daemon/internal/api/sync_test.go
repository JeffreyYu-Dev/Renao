package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"daemon/internal/api/daemonv1"
	"daemon/internal/cloud"
	"daemon/internal/session"
	"daemon/internal/syncengine"
)

type fakeSync struct {
	now   syncengine.Overview
	files []syncengine.Unsent
	err   error // after all files

	stuck, tried bool
	name         string

	finished []syncengine.Finished
	since    time.Time

	settled   [][]syncengine.Unsettled // what each part leaves. Each part settles 1,000
	path      string
	choice    syncengine.Choice
	computer  string
	settleErr error // after all parts
}

func (f *fakeSync) Settle(_ context.Context, path string, choice syncengine.Choice, computer string, each func(int, []syncengine.Unsettled) error) error {
	f.path, f.choice, f.computer = path, choice, computer
	for _, left := range f.settled {
		if err := each(1000, left); err != nil {
			return err
		}
	}
	return f.settleErr
}

func (f *fakeSync) TryNow(_ context.Context, path string) error {
	f.path, f.tried = path, true
	return f.err
}

func (f *fakeSync) Rename(_ context.Context, file, name string) error {
	f.path, f.name = file, name
	return f.err
}

func (f *fakeSync) SetPaused(_ context.Context, paused bool) error {
	f.now.Paused = paused
	return f.err
}

func (f *fakeSync) SetUploadLimit(_ context.Context, bytes int64) error {
	f.now.UploadLimit = bytes
	return f.err
}

func (f *fakeSync) Finished(_ context.Context, since time.Time) ([]syncengine.Finished, error) {
	f.since = since
	return f.finished, f.err
}

func (f *fakeSync) Watch(context.Context) <-chan syncengine.Overview {
	states := make(chan syncengine.Overview, 1)
	states <- f.now
	close(states)
	return states
}

func (f *fakeSync) Changes(_ context.Context, stuck bool, each func(string, []syncengine.Unsent) error) error {
	f.stuck = stuck
	for start := 0; start < len(f.files); start += 500 {
		if err := each("/a", f.files[start:min(start+500, len(f.files))]); err != nil {
			return err
		}
	}
	return f.err
}

func TestWatchSync(t *testing.T) {
	fake := &fakeSync{now: syncengine.Overview{Paused: true, UploadLimit: 5_000_000, Offline: true, SyncedAt: time.Unix(1_798_743_120, 5), UploadSpeed: 11, DownloadSpeed: 12, Revision: 13,
		Transfers: []syncengine.Transfer{{Folder: "/a", Path: "d/x", Done: 3, Total: 5_000_000_000}, {Folder: "/a", Path: "y", Download: true, Total: 1}}, Folders: []syncengine.State{
			{Folder: syncengine.Folder{ID: 1, Path: "/a", Marker: "m"}, Phase: syncengine.Watching, Changes: 1, Skipped: 2, Unreadable: 3, Outdated: 4, NameTaken: 5, Failing: 6,
				ToDownload: 7, ToDownloadBytes: 8_000_000_000, NotDownloaded: 9, ToUploadBytes: 10_000_000_000},
			{Folder: syncengine.Folder{Path: "/b"}, Phase: syncengine.Looking},
			{Folder: syncengine.Folder{Path: "/c"}, Phase: syncengine.Away},
		}}}
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, fake))
	stream, err := client.WatchSync(t.Context(), &daemonv1.WatchSyncRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	want := &daemonv1.WatchSyncResponse{Paused: true, UploadLimit: 5_000_000, Offline: true, SyncedAt: 1_798_743_120, UploadSpeed: 11, DownloadSpeed: 12, Revision: 13,
		Transfers: []*daemonv1.Transfer{{Folder: "/a", Path: "d/x", Done: 3, Total: 5_000_000_000}, {Folder: "/a", Path: "y", Download: true, Total: 1}}, Folders: []*daemonv1.FolderSync{
			{Path: "/a", Phase: daemonv1.FolderPhase_FOLDER_PHASE_WATCHING, Changes: 1, Skipped: 2, Unreadable: 3, Outdated: 4, NameTaken: 5, Failing: 6,
				ToDownload: 7, ToDownloadBytes: 8_000_000_000, NotDownloaded: 9, ToUploadBytes: 10_000_000_000},
			{Path: "/b", Phase: daemonv1.FolderPhase_FOLDER_PHASE_LOOKING},
			{Path: "/c", Phase: daemonv1.FolderPhase_FOLDER_PHASE_AWAY},
		}}
	if !proto.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	fake.now = syncengine.Overview{}
	if stream, err = client.WatchSync(t.Context(), &daemonv1.WatchSyncRequest{}); err != nil {
		t.Fatal(err)
	}
	if got, err := stream.Recv(); err != nil || !proto.Equal(got, &daemonv1.WatchSyncResponse{}) {
		t.Errorf("nothing synced yet: got %v, %v", got, err)
	}
}

func TestListFinished(t *testing.T) {
	fake := &fakeSync{finished: []syncengine.Finished{
		{Folder: "/a", Path: "d/x", Size: 5_000_000_000, Download: true, At: time.Unix(200, 0)}, {Folder: "/b", Path: "y", At: time.Unix(100, 0)}}}
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, fake))
	got, err := client.ListFinished(t.Context(), &daemonv1.ListFinishedRequest{Since: 99})
	want := &daemonv1.ListFinishedResponse{Files: []*daemonv1.FinishedFile{
		{Folder: "/a", Path: "d/x", Size: 5_000_000_000, Download: true, At: 200}, {Folder: "/b", Path: "y", At: 100}}}
	if err != nil || !proto.Equal(got, want) || !fake.since.Equal(time.Unix(99, 0)) {
		t.Errorf("got %v, %v, since %v, want %v", got, err, fake.since, want)
	}
	fake.err = errors.New("secret-token")
	_, err = client.ListFinished(t.Context(), &daemonv1.ListFinishedRequest{})
	wantInternal(t, err)
}

func TestPauseAndLimit(t *testing.T) {
	fake := &fakeSync{}
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, fake))
	for _, paused := range []bool{true, false} {
		if _, err := client.SetPaused(t.Context(), &daemonv1.SetPausedRequest{Paused: paused}); err != nil || fake.now.Paused != paused {
			t.Errorf("paused is %t, %v", fake.now.Paused, err)
		}
	}
	for limit, ok := range map[int64]bool{0: true, 1000: true, 100_000_000_000: true, -1: false, 999: false, 100_000_000_001: false} {
		fake.now.UploadLimit = 7
		_, err := client.SetUploadLimit(t.Context(), &daemonv1.SetUploadLimitRequest{BytesPerSecond: limit})
		if ok && (err != nil || fake.now.UploadLimit != limit) || !ok && (status.Code(err) != codes.InvalidArgument || fake.now.UploadLimit != 7) {
			t.Errorf("%d: got %d, %v", limit, fake.now.UploadLimit, err)
		}
	}
	fake.err = errors.New("secret-token")
	_, err := client.SetPaused(t.Context(), &daemonv1.SetPausedRequest{})
	wantInternal(t, err)
}

func TestListChanges(t *testing.T) {
	file := func(path string, change syncengine.Change, from string, waiting syncengine.Reason) syncengine.Unsent {
		return syncengine.Unsent{File: syncengine.File{Path: path, Change: change, MovedFrom: from}, Waiting: waiting}
	}
	fake := &fakeSync{files: []syncengine.Unsent{
		file("added", syncengine.Added, "", ""),
		file("edited", syncengine.Edited, "before", ""),
		file("moved", syncengine.Moved, "from", ""),
		file("deleted", syncengine.Deleted, "", ""),
		{File: syncengine.File{Path: "1", Change: syncengine.Edited}, Waiting: syncengine.Outdated, Computers: []string{"iMac", "Mini"}},
		file("2", syncengine.Added, "", syncengine.NameTaken),
		file("3", syncengine.Added, "", syncengine.Unreadable),
		file("4", syncengine.Added, "", syncengine.TooLarge),
		file("5", syncengine.Added, "", syncengine.Failing),
		file("6", syncengine.Download, "", syncengine.NameTaken),
		file("7", syncengine.Download, "", syncengine.NoRoom),
		file("8", syncengine.Download, "", syncengine.Unwritable),
		file("9", syncengine.Download, "", syncengine.Failing),
		{File: syncengine.File{Path: "10", Change: syncengine.Added, Stat: syncengine.Stat{Size: 5_000_000_000}}, Waiting: syncengine.StorageFull, Kept: 4_000_000_000, RetryAt: 1_798_743_120},
		{File: syncengine.File{Path: "11", Change: syncengine.Added}, Waiting: syncengine.NameTaken, Other: "d/11"},
		file("12", syncengine.Closed, "", syncengine.Unreadable),
	}}
	want := []*daemonv1.FileChange{
		{Path: "added", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED},
		{Path: "edited", Kind: daemonv1.ChangeKind_CHANGE_KIND_EDITED, MovedFrom: "before"},
		{Path: "moved", Kind: daemonv1.ChangeKind_CHANGE_KIND_MOVED, MovedFrom: "from"},
		{Path: "deleted", Kind: daemonv1.ChangeKind_CHANGE_KIND_DELETED},
		{Path: "1", Kind: daemonv1.ChangeKind_CHANGE_KIND_EDITED, Waiting: daemonv1.WaitReason_WAIT_REASON_OUTDATED, Computers: []string{"iMac", "Mini"}},
		{Path: "2", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN},
		{Path: "3", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_UNREADABLE},
		{Path: "4", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_TOO_LARGE},
		{Path: "5", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_FAILING},
		{Path: "6", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN},
		{Path: "7", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_NO_ROOM},
		{Path: "8", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_UNWRITABLE},
		{Path: "9", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_FAILING},
		{Path: "10", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_STORAGE_FULL,
			Size: 5_000_000_000, Kept: 4_000_000_000, RetryAt: 1_798_743_120},
		{Path: "11", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN, Other: "d/11"},
		{Path: "12", Kind: daemonv1.ChangeKind_CHANGE_KIND_FOLDER, Waiting: daemonv1.WaitReason_WAIT_REASON_UNREADABLE},
	}
	for i := len(want); i < 1203; i++ {
		fake.files = append(fake.files, file(fmt.Sprint(i), syncengine.Added, "", ""))
		want = append(want, &daemonv1.FileChange{Path: fmt.Sprint(i), Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED})
	}
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, fake))

	// list reads all changes, and returns how the stream ended.
	stuck := false
	list := func() (got []*daemonv1.FileChange, end error) {
		stream, err := client.ListChanges(t.Context(), &daemonv1.ListChangesRequest{Stuck: stuck})
		if err != nil {
			t.Fatal(err)
		}
		for {
			resp, err := stream.Recv()
			if err != nil {
				return got, err
			}
			if resp.GetFolder() != "/a" {
				t.Errorf("folder: got %q", resp.GetFolder())
			}
			got = append(got, resp.GetChanges()...)
		}
	}
	got, end := list()
	if end != io.EOF {
		t.Fatal(end)
	}
	if fake.stuck {
		t.Error("it asked only for what's stuck")
	}
	stuck = true
	if list(); !fake.stuck {
		t.Error("it asked for everything")
	}
	if !proto.Equal(&daemonv1.ListChangesResponse{Changes: got}, &daemonv1.ListChangesResponse{Changes: want}) {
		t.Errorf("got %d changes: %v", len(got), got[:min(5, len(got))])
	}

	fake.err = errors.New("secret-token")
	_, end = list()
	wantInternal(t, end)
}

func TestTryNowAndRename(t *testing.T) {
	fake := &fakeSync{}
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, fake))
	if _, err := client.TryNow(t.Context(), &daemonv1.TryNowRequest{Path: "/a/x"}); err != nil || !fake.tried || fake.path != "/a/x" {
		t.Errorf("got %q, %v", fake.path, err)
	}
	if _, err := client.RenameFile(t.Context(), &daemonv1.RenameFileRequest{Path: "/a/y", Name: "z"}); err != nil || fake.path != "/a/y" || fake.name != "z" {
		t.Errorf("got %q, %q, %v", fake.path, fake.name, err)
	}
	for err, want := range map[error]codes.Code{
		syncengine.ErrNoFolder:  codes.NotFound,
		syncengine.ErrNoFile:    codes.NotFound,
		syncengine.ErrNameTaken: codes.AlreadyExists,
		syncengine.ErrBadName:   codes.InvalidArgument,
		fmt.Errorf("%w: secret-token", syncengine.ErrCantRename): codes.FailedPrecondition,
	} {
		fake.err = err
		_, got := client.RenameFile(t.Context(), &daemonv1.RenameFileRequest{})
		if status.Code(got) != want || strings.Contains(got.Error(), "secret") {
			t.Errorf("%v: got %v", err, got)
		}
	}
	fake.err = syncengine.ErrNoFolder
	if _, err := client.TryNow(t.Context(), &daemonv1.TryNowRequest{}); status.Code(err) != codes.NotFound {
		t.Errorf("got %v", err)
	}
	fake.err = errors.New("secret-token")
	_, err := client.TryNow(t.Context(), &daemonv1.TryNowRequest{})
	wantInternal(t, err)
	_, err = client.RenameFile(t.Context(), &daemonv1.RenameFileRequest{})
	wantInternal(t, err)
}

func TestSettle(t *testing.T) {
	fake := &fakeSync{settled: [][]syncengine.Unsettled{
		{{Path: "/a/1", Why: syncengine.Syncing}, {Path: "/a/2", Why: syncengine.Which, Computers: []string{"iMac", "Mini"}}},
		{{Path: "/a/3", Why: syncengine.Changed}},
		nil,
	}}
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, fake))
	// settle returns the parts, and how the stream ended.
	settle := func(req *daemonv1.SettleRequest) (got []*daemonv1.SettleResponse, end error) {
		t.Helper()
		stream, err := client.Settle(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		for {
			resp, err := stream.Recv()
			if err != nil {
				return got, err
			}
			got = append(got, resp)
		}
	}
	const mine, theirs, both = daemonv1.SettleChoice_SETTLE_CHOICE_MINE, daemonv1.SettleChoice_SETTLE_CHOICE_THEIRS, daemonv1.SettleChoice_SETTLE_CHOICE_BOTH

	got, end := settle(&daemonv1.SettleRequest{Path: "/a", Choice: theirs, Computer: "iMac"})
	want := []*daemonv1.SettleResponse{
		{Settled: 1000, Unsettled: []*daemonv1.Unsettled{
			{Path: "/a/1", Problem: daemonv1.SettleProblem_SETTLE_PROBLEM_SYNCING},
			{Path: "/a/2", Problem: daemonv1.SettleProblem_SETTLE_PROBLEM_WHICH, Computers: []string{"iMac", "Mini"}}}},
		{Settled: 1000, Unsettled: []*daemonv1.Unsettled{{Path: "/a/3", Problem: daemonv1.SettleProblem_SETTLE_PROBLEM_CHANGED}}},
		{Settled: 1000},
	}
	if end != io.EOF || len(got) != len(want) {
		t.Fatalf("got %v, %v", got, end)
	}
	for i := range want {
		if !proto.Equal(got[i], want[i]) {
			t.Errorf("part %d: got %v, want %v", i, got[i], want[i])
		}
	}
	if fake.path != "/a" || fake.choice != syncengine.Theirs || fake.computer != "iMac" {
		t.Errorf("it was asked for %q, %q, %q", fake.path, fake.choice, fake.computer)
	}
	for choice, want := range map[daemonv1.SettleChoice]syncengine.Choice{mine: syncengine.Mine, theirs: syncengine.Theirs, both: syncengine.Both} {
		if _, end := settle(&daemonv1.SettleRequest{Path: "/a", Choice: choice}); end != io.EOF || fake.choice != want {
			t.Errorf("%v: got %q, %v", choice, fake.choice, end)
		}
	}

	for what, test := range map[string]struct {
		req  *daemonv1.SettleRequest
		err  error
		code codes.Code
		text string
	}{
		"no choice":       {&daemonv1.SettleRequest{Path: "/a"}, nil, codes.InvalidArgument, "choose mine, theirs or both"},
		"a newer choice":  {&daemonv1.SettleRequest{Path: "/a", Choice: 99}, nil, codes.InvalidArgument, "choose mine, theirs or both"},
		"mine, of others": {&daemonv1.SettleRequest{Path: "/a", Choice: mine, Computer: "iMac"}, nil, codes.InvalidArgument, "a computer is only for theirs"},
		"both, of others": {&daemonv1.SettleRequest{Path: "/a", Choice: both, Computer: "iMac"}, nil, codes.InvalidArgument, "a computer is only for theirs"},
		"no folder":       {&daemonv1.SettleRequest{Path: "/b", Choice: mine}, syncengine.ErrNoFolder, codes.NotFound, "it isn't in a folder that syncs"},
		"signed out":      {&daemonv1.SettleRequest{Path: "/a", Choice: mine}, fmt.Errorf("%w: %w", syncengine.ErrNoAnswer, session.ErrSignedOut), codes.Unauthenticated, "not signed in"},
		"not signed in anymore": {&daemonv1.SettleRequest{Path: "/a", Choice: mine}, fmt.Errorf("%w: %w", syncengine.ErrNoAnswer, cloud.ErrSignedOut),
			codes.Unauthenticated, "not signed in"},
		"no server": {&daemonv1.SettleRequest{Path: "/a", Choice: mine}, fmt.Errorf("%w: secret-token", syncengine.ErrNoAnswer), codes.FailedPrecondition,
			"can't reach the server"},
	} {
		fake.settleErr, fake.choice = test.err, ""
		_, end := settle(test.req)
		if status.Code(end) != test.code || status.Convert(end).Message() != test.text {
			t.Errorf("%s: got %v, want %v: %s", what, end, test.code, test.text)
		}
		if test.code == codes.InvalidArgument && fake.choice != "" {
			t.Errorf("%s: it was settled", what)
		}
	}
	fake.settleErr = errors.New("secret-token")
	_, end = settle(&daemonv1.SettleRequest{Path: "/a", Choice: mine})
	wantInternal(t, end)
}
