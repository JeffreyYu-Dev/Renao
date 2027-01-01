package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"daemon/internal/api/daemonv1"
	"daemon/internal/cloud"
	"daemon/internal/folders"
	"daemon/internal/session"
)

type fakeLibraries struct {
	list []cloud.Library
	err  error
}

func (f *fakeLibraries) Libraries(context.Context) ([]cloud.Library, error) { return f.list, f.err }

func (f *fakeLibraries) Storage(context.Context) (int64, int64, error) {
	return 60_500_000_000, 100_000_000_000, f.err
}

func TestGetStorage(t *testing.T) {
	server := &fakeLibraries{}
	client := daemonv1.NewLibraryServiceClient(dialAll(t, &fakeSession{}, nil, nil, nil, server))
	got, err := client.GetStorage(t.Context(), &daemonv1.GetStorageRequest{})
	if err != nil || got.GetUsedBytes() != 60_500_000_000 || got.GetLimitBytes() != 100_000_000_000 {
		t.Errorf("got %v, %v", got, err)
	}
	for err, want := range map[error]codes.Code{cloud.ErrSignedOut: codes.Unauthenticated, errors.New("secret-token"): codes.FailedPrecondition} {
		server.err = err
		if _, got := client.GetStorage(t.Context(), &daemonv1.GetStorageRequest{}); status.Code(got) != want || strings.Contains(got.Error(), "secret") {
			t.Errorf("%v: got %v", err, got)
		}
	}
}

func TestLibraries(t *testing.T) {
	chosen := &fakeFolders{status: folders.Status{User: "ada", Folders: []folders.Folder{{Path: "/a", Library: "1"}, {Path: "/b"}}}}
	server := &fakeLibraries{list: []cloud.Library{{ID: "1", Name: "Documents"}, {ID: "2", Name: "Projects"}}}
	client := daemonv1.NewLibraryServiceClient(dialAll(t, &fakeSession{}, chosen, nil, nil, server))

	got, err := client.ListLibraries(t.Context(), &daemonv1.ListLibrariesRequest{})
	want := &daemonv1.ListLibrariesResponse{Libraries: []*daemonv1.Library{
		{Id: "1", Name: "Documents", Folder: "/a"}, {Id: "2", Name: "Projects"},
	}}
	if err != nil || !proto.Equal(got, want) {
		t.Errorf("got %v, %v", got, err)
	}

	const (
		notFound    = daemonv1.ConnectProblem_CONNECT_PROBLEM_NOT_FOUND
		cantOpen    = daemonv1.ConnectProblem_CONNECT_PROBLEM_CANT_OPEN
		overlaps    = daemonv1.ConnectProblem_CONNECT_PROBLEM_OVERLAPS
		alreadyHere = daemonv1.ConnectProblem_CONNECT_PROBLEM_ALREADY_HERE
		needsFolder = daemonv1.ConnectProblem_CONNECT_PROBLEM_NEEDS_FOLDER
	)
	for _, test := range []struct {
		library string
		err     error
		want    *daemonv1.ConnectLibraryResponse
	}{
		{"2", nil, &daemonv1.ConnectLibraryResponse{Folder: "/c"}},
		{"3", nil, &daemonv1.ConnectLibraryResponse{Problem: notFound}},
		{"", nil, &daemonv1.ConnectLibraryResponse{Problem: notFound}},
		{"2", &folders.CantOpenError{Path: "/c", Err: errors.New("no")}, &daemonv1.ConnectLibraryResponse{Folder: "/c", Problem: cantOpen}},
		{"2", &folders.OverlapError{Path: "/a/c", Other: "/a"}, &daemonv1.ConnectLibraryResponse{Folder: "/a/c", Problem: overlaps, OtherFolder: "/a"}},
		{"2", &folders.AlreadyHereError{Folder: "/a"}, &daemonv1.ConnectLibraryResponse{Problem: alreadyHere, OtherFolder: "/a"}},
		{"2", folders.ErrNeedsFolder, &daemonv1.ConnectLibraryResponse{Problem: needsFolder}},
	} {
		chosen.connected, chosen.err = "", test.err
		got, err := client.ConnectLibrary(t.Context(), &daemonv1.ConnectLibraryRequest{LibraryId: test.library, Folder: "/c"})
		if err != nil || !proto.Equal(got, test.want) {
			t.Errorf("%q, %v: got %v, %v", test.library, test.err, got, err)
		}
		if wanted := map[bool]string{true: "2 Projects /c"}[test.library == "2"]; chosen.connected != wanted {
			t.Errorf("%q: connected %q, want %q", test.library, chosen.connected, wanted)
		}
	}
	chosen.err = nil
	moved := &daemonv1.ConnectLibraryRequest{LibraryId: "1", Folder: "/new", Instead: true}
	if got, err := client.ConnectLibrary(t.Context(), moved); err != nil || got.GetFolder() != "/new" || chosen.connected != "1 Documents /new instead" {
		t.Errorf("one that moved: got %v, %v and connected %q", got, err, chosen.connected)
	}
	chosen.err = errors.New("secret-token")
	_, err = client.ConnectLibrary(t.Context(), &daemonv1.ConnectLibraryRequest{LibraryId: "2"})
	wantInternal(t, err)
	chosen.err = folders.ErrNobody
	if _, err := client.ConnectLibrary(t.Context(), &daemonv1.ConnectLibraryRequest{LibraryId: "2"}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("nobody: got %v", err)
	}

	for _, test := range []struct {
		err  error
		want codes.Code
	}{
		{fmt.Errorf("get a token: %w", session.ErrSignedOut), codes.Unauthenticated},
		{fmt.Errorf("list: %w", cloud.ErrSignedOut), codes.Unauthenticated},
		{errors.New("secret-token"), codes.FailedPrecondition},
	} {
		server.err = test.err
		_, listErr := client.ListLibraries(t.Context(), &daemonv1.ListLibrariesRequest{})
		_, connectErr := client.ConnectLibrary(t.Context(), &daemonv1.ConnectLibraryRequest{LibraryId: "2"})
		for _, err := range []error{listErr, connectErr} {
			if status.Code(err) != test.want || strings.Contains(err.Error(), "secret-token") {
				t.Errorf("%v: got %v", test.err, err)
			}
		}
	}
}
