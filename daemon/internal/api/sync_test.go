package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"google.golang.org/protobuf/proto"

	"daemon/internal/api/daemonv1"
	"daemon/internal/syncengine"
)

type fakeSync struct {
	states []syncengine.State
	files  []syncengine.Unsent
	err    error // after all files
}

func (f *fakeSync) Watch(context.Context) <-chan []syncengine.State {
	states := make(chan []syncengine.State, 1)
	states <- f.states
	close(states)
	return states
}

func (f *fakeSync) Changes(_ context.Context, each func(string, []syncengine.Unsent) error) error {
	for start := 0; start < len(f.files); start += 500 {
		if err := each("/a", f.files[start:min(start+500, len(f.files))]); err != nil {
			return err
		}
	}
	return f.err
}

func TestWatchSync(t *testing.T) {
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, &fakeSync{states: []syncengine.State{
		{Folder: syncengine.Folder{ID: 1, Path: "/a", Marker: "m"}, Phase: syncengine.Watching, Changes: 1, Skipped: 2, Unreadable: 3, Outdated: 4, NameTaken: 5, Failing: 6,
			ToDownload: 7, ToDownloadBytes: 8_000_000_000, NotDownloaded: 9},
		{Folder: syncengine.Folder{Path: "/b"}, Phase: syncengine.Looking},
		{Folder: syncengine.Folder{Path: "/c"}, Phase: syncengine.Away},
	}}))
	stream, err := client.WatchSync(t.Context(), &daemonv1.WatchSyncRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	want := &daemonv1.WatchSyncResponse{Folders: []*daemonv1.FolderSync{
		{Path: "/a", Phase: daemonv1.FolderPhase_FOLDER_PHASE_WATCHING, Changes: 1, Skipped: 2, Unreadable: 3, Outdated: 4, NameTaken: 5, Failing: 6,
			ToDownload: 7, ToDownloadBytes: 8_000_000_000, NotDownloaded: 9},
		{Path: "/b", Phase: daemonv1.FolderPhase_FOLDER_PHASE_LOOKING},
		{Path: "/c", Phase: daemonv1.FolderPhase_FOLDER_PHASE_AWAY},
	}}
	if !proto.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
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
		file("1", syncengine.Added, "", syncengine.Outdated),
		file("2", syncengine.Added, "", syncengine.NameTaken),
		file("3", syncengine.Added, "", syncengine.Unreadable),
		file("4", syncengine.Added, "", syncengine.TooLarge),
		file("5", syncengine.Added, "", syncengine.Failing),
		file("6", syncengine.Download, "", syncengine.NameTaken),
		file("7", syncengine.Download, "", syncengine.NoRoom),
		file("8", syncengine.Download, "", syncengine.Unwritable),
		file("9", syncengine.Download, "", syncengine.Failing),
	}}
	want := []*daemonv1.FileChange{
		{Path: "added", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED},
		{Path: "edited", Kind: daemonv1.ChangeKind_CHANGE_KIND_EDITED, MovedFrom: "before"},
		{Path: "moved", Kind: daemonv1.ChangeKind_CHANGE_KIND_MOVED, MovedFrom: "from"},
		{Path: "deleted", Kind: daemonv1.ChangeKind_CHANGE_KIND_DELETED},
		{Path: "1", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_OUTDATED},
		{Path: "2", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN},
		{Path: "3", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_UNREADABLE},
		{Path: "4", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_TOO_LARGE},
		{Path: "5", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED, Waiting: daemonv1.WaitReason_WAIT_REASON_FAILING},
		{Path: "6", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN},
		{Path: "7", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_NO_ROOM},
		{Path: "8", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_UNWRITABLE},
		{Path: "9", Kind: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD, Waiting: daemonv1.WaitReason_WAIT_REASON_FAILING},
	}
	for i := len(want); i < 1203; i++ {
		fake.files = append(fake.files, file(fmt.Sprint(i), syncengine.Added, "", ""))
		want = append(want, &daemonv1.FileChange{Path: fmt.Sprint(i), Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED})
	}
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, fake))

	// list reads all changes, and returns how the stream ended.
	list := func() (got []*daemonv1.FileChange, end error) {
		stream, err := client.ListChanges(t.Context(), &daemonv1.ListChangesRequest{})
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
	if !proto.Equal(&daemonv1.ListChangesResponse{Changes: got}, &daemonv1.ListChangesResponse{Changes: want}) {
		t.Errorf("got %d changes: %v", len(got), got[:min(5, len(got))])
	}

	fake.err = errors.New("secret-token")
	_, end = list()
	wantInternal(t, end)
}
