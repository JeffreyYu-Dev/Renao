package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/folders"
)

type fakeFolders struct {
	set       []string
	connected string
	err       error
	status    folders.Status
}

func (f *fakeFolders) Current() folders.Status { return f.status }

func (f *fakeFolders) Connect(library, name, path string, instead bool) (string, error) {
	f.connected = library + " " + name + " " + path
	if instead {
		f.connected += " instead"
	}
	return path, f.err
}

func (f *fakeFolders) Check(string) error { return f.err }

func (f *fakeFolders) Set(paths []string) error {
	f.set = paths
	return f.err
}

func (f *fakeFolders) Watch(context.Context) <-chan folders.Status {
	statuses := make(chan folders.Status, 1)
	statuses <- f.status
	close(statuses)
	return statuses
}

func TestFolders(t *testing.T) {
	fake := &fakeFolders{status: folders.Status{Folders: []folders.Folder{{Path: "/a"}}, Chosen: true}}
	client := daemonv1.NewFolderServiceClient(dial(t, &fakeSession{}, fake, nil))
	stream, err := client.WatchFolders(t.Context(), &daemonv1.WatchFoldersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := stream.Recv(); err != nil || !got.GetChosen() || !slices.Equal(got.GetPaths(), []string{"/a"}) {
		t.Errorf("got %v, %v", got, err)
	}

	for _, user := range []string{"ada", ""} {
		fake.status.User = user
		stream, err := client.WatchFolders(t.Context(), &daemonv1.WatchFoldersRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := stream.Recv(); err != nil || got.UserId == nil || got.GetUserId() != user {
			t.Errorf("for %q: got %v, %v", user, got, err)
		}
	}

	check := func(canOpen bool, cantOpen string) {
		t.Helper()
		if got, err := client.CheckFolder(t.Context(), &daemonv1.CheckFolderRequest{Path: "/b"}); err != nil || got.GetCanOpen() != canOpen {
			t.Errorf("check: got %v, %v", got, err)
		}
		got, err := client.SetFolders(t.Context(), &daemonv1.SetFoldersRequest{Paths: []string{"/a", "/b"}})
		if err != nil || got.GetCantOpen() != cantOpen || !slices.Equal(fake.set, []string{"/a", "/b"}) {
			t.Errorf("set: got %v, %v", got, err)
		}
	}
	check(true, "")
	fake.err = &folders.CantOpenError{Path: "/b", Err: errors.New("no")}
	check(false, "/b")

	fake.err = folders.ErrNobody
	if _, err := client.SetFolders(t.Context(), &daemonv1.SetFoldersRequest{}); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("nobody is signed in: got %v", err)
	}

	fake.err = errors.New("secret-token")
	_, err = client.SetFolders(t.Context(), &daemonv1.SetFoldersRequest{})
	wantInternal(t, err)
}
