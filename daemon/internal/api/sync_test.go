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
	files  []syncengine.File
	err    error // after all files
}

func (f *fakeSync) Watch(context.Context) <-chan []syncengine.State {
	states := make(chan []syncengine.State, 1)
	states <- f.states
	close(states)
	return states
}

func (f *fakeSync) Changes(_ context.Context, each func(string, []syncengine.File) error) error {
	for start := 0; start < len(f.files); start += 500 {
		if err := each("/a", f.files[start:min(start+500, len(f.files))]); err != nil {
			return err
		}
	}
	return f.err
}

func TestWatchSync(t *testing.T) {
	client := daemonv1.NewSyncServiceClient(dial(t, &fakeSession{}, nil, &fakeSync{states: []syncengine.State{
		{Folder: syncengine.Folder{ID: 1, Path: "/a", Marker: "m"}, Phase: syncengine.Watching, Changes: 1, Skipped: 2, Unreadable: 3},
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
		{Path: "/a", Phase: daemonv1.FolderPhase_FOLDER_PHASE_WATCHING, Changes: 1, Skipped: 2, Unreadable: 3},
		{Path: "/b", Phase: daemonv1.FolderPhase_FOLDER_PHASE_LOOKING},
		{Path: "/c", Phase: daemonv1.FolderPhase_FOLDER_PHASE_AWAY},
	}}
	if !proto.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestListChanges(t *testing.T) {
	fake := &fakeSync{files: []syncengine.File{
		{Path: "added", Change: syncengine.Added},
		{Path: "edited", Change: syncengine.Edited, MovedFrom: "before"},
		{Path: "moved", Change: syncengine.Moved, MovedFrom: "from"},
		{Path: "deleted", Change: syncengine.Deleted},
	}}
	want := []*daemonv1.FileChange{
		{Path: "added", Kind: daemonv1.ChangeKind_CHANGE_KIND_ADDED},
		{Path: "edited", Kind: daemonv1.ChangeKind_CHANGE_KIND_EDITED, MovedFrom: "before"},
		{Path: "moved", Kind: daemonv1.ChangeKind_CHANGE_KIND_MOVED, MovedFrom: "from"},
		{Path: "deleted", Kind: daemonv1.ChangeKind_CHANGE_KIND_DELETED},
	}
	for i := len(want); i < 1203; i++ {
		fake.files = append(fake.files, syncengine.File{Path: fmt.Sprint(i), Change: syncengine.Added})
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
