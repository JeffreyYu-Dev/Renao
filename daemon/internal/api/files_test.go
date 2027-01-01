package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"daemon/internal/api/daemonv1"
	"daemon/internal/syncengine"
)

type fakeFiles struct {
	asked string
	err   error
}

func (f *fakeFiles) List(_ context.Context, path string, each func([]syncengine.Entry) error) error {
	f.asked = path
	return errors.Join(
		each([]syncengine.Entry{{Name: "d", Dir: true, Here: true, In: syncengine.Totals{Files: 6, Size: 5, ModifiedNS: 4_999_999_999, ToUpload: 3, ToDownload: 2, Waiting: 1}}}),
		each([]syncengine.Entry{{Name: "x", Size: 7, ModifiedNS: 8e9, State: syncengine.Waits, Waiting: syncengine.NoRoom}, {Name: "y", Here: true}}),
		f.err)
}

func (f *fakeFiles) Totals(_ context.Context, path string) (syncengine.Totals, error) {
	f.asked = path
	return syncengine.Totals{Files: 6, Size: 5, ModifiedNS: 4e9, ToUpload: 3, ToDownload: 2, Waiting: 1}, f.err
}

func (f *fakeFiles) MakeFolder(_ context.Context, in, name string) (string, error) {
	f.asked = in + " " + name
	return "/a/made", f.err
}

func (f *fakeFiles) Move(_ context.Context, paths []string, to string) ([]syncengine.Result, error) {
	return f.change("move", paths, to)
}

func (f *fakeFiles) Copy(_ context.Context, paths []string, to string) ([]syncengine.Result, error) {
	return f.change("copy", paths, to)
}

func (f *fakeFiles) Delete(_ context.Context, paths []string, forGood bool) ([]syncengine.Result, error) {
	return f.change("delete", paths, fmt.Sprint(forGood))
}

func (f *fakeFiles) change(what string, paths []string, more string) ([]syncengine.Result, error) {
	f.asked = fmt.Sprintln(what, paths, more)
	return []syncengine.Result{{Path: "/a/x", Now: "/b/x 2"}, {Path: "/a/y", Problem: syncengine.NotSent, NotSent: 3}}, f.err
}

func TestFiles(t *testing.T) {
	fake := &fakeFiles{}
	client := daemonv1.NewFileServiceClient(dialServer(t, NewServer(nil, nil, nil, nil, nil, fake)))
	list := func() (entries []*daemonv1.FolderEntry, err error) {
		stream, err := client.ListFolder(t.Context(), &daemonv1.ListFolderRequest{Path: "/a"})
		for err == nil {
			var part *daemonv1.ListFolderResponse
			part, err = stream.Recv()
			entries = append(entries, part.GetEntries()...)
		}
		if err == io.EOF {
			err = nil
		}
		return entries, err
	}
	entries, err := list()
	want := []*daemonv1.FolderEntry{
		{Name: "d", Folder: true, Here: true, Size: 5, ModifiedAt: 4, Files: 6, ToUpload: 3, ToDownload: 2, WaitingFiles: 1},
		{Name: "x", Size: 7, ModifiedAt: 8, State: daemonv1.FileState_FILE_STATE_WAITING, Waiting: daemonv1.WaitReason_WAIT_REASON_NO_ROOM},
		{Name: "y", Here: true, State: daemonv1.FileState_FILE_STATE_SYNCED},
	}
	if err != nil || fake.asked != "/a" || !slices.EqualFunc(entries, want, func(a, b *daemonv1.FolderEntry) bool { return proto.Equal(a, b) }) {
		t.Errorf("got %v, %v", entries, err)
	}
	totals, err := client.GetTotals(t.Context(), &daemonv1.GetTotalsRequest{Path: "/b"})
	if !proto.Equal(totals, &daemonv1.GetTotalsResponse{Files: 6, Size: 5, ModifiedAt: 4, ToUpload: 3, ToDownload: 2, WaitingFiles: 1}) || fake.asked != "/b" {
		t.Errorf("got %v, %v", totals, err)
	}
	made, err := client.MakeFolder(t.Context(), &daemonv1.MakeFolderRequest{Folder: "/a", Name: "New"})
	if made.GetPath() != "/a/made" || fake.asked != "/a New" {
		t.Errorf("got %v, %v", made, err)
	}

	results := []*daemonv1.FileResult{{Path: "/a/x", Now: "/b/x 2"}, {Path: "/a/y", Problem: daemonv1.FileProblem_FILE_PROBLEM_NOT_SENT, NotSent: 3}}
	paths := []string{"/a/x", "/a/y"}
	expect := func(got []*daemonv1.FileResult, err error, asked string) {
		t.Helper()
		if err != nil || !slices.EqualFunc(got, results, func(a, b *daemonv1.FileResult) bool { return proto.Equal(a, b) }) || fake.asked != asked+"\n" {
			t.Errorf("got %v, %v, and it was asked to %s", got, err, fake.asked)
		}
	}
	moved, err := client.MoveFiles(t.Context(), &daemonv1.MoveFilesRequest{Paths: paths, Folder: "/b"})
	expect(moved.GetResults(), err, "move [/a/x /a/y] /b")
	copied, err := client.CopyFiles(t.Context(), &daemonv1.CopyFilesRequest{Paths: paths, Folder: "/b"})
	expect(copied.GetResults(), err, "copy [/a/x /a/y] /b")
	deleted, err := client.DeleteFiles(t.Context(), &daemonv1.DeleteFilesRequest{Paths: paths, ForGood: true})
	expect(deleted.GetResults(), err, "delete [/a/x /a/y] true")

	for err, want := range map[error]codes.Code{
		syncengine.ErrNoFolder: codes.NotFound,
		syncengine.ErrNoDir:    codes.NotFound,
		syncengine.ErrAway:     codes.FailedPrecondition,
		syncengine.ErrBadName:  codes.InvalidArgument,
		syncengine.ErrNoSpace:  codes.ResourceExhausted,
		fmt.Errorf("%w: secret-token", syncengine.ErrNotAllowed): codes.PermissionDenied,
		errors.New("secret-token"):                               codes.Internal,
	} {
		fake.err = err
		_, listed := list()
		_, counted := client.GetTotals(t.Context(), &daemonv1.GetTotalsRequest{})
		_, made := client.MakeFolder(t.Context(), &daemonv1.MakeFolderRequest{})
		_, moved := client.MoveFiles(t.Context(), &daemonv1.MoveFilesRequest{})
		_, copied := client.CopyFiles(t.Context(), &daemonv1.CopyFilesRequest{})
		_, deleted := client.DeleteFiles(t.Context(), &daemonv1.DeleteFilesRequest{})
		for _, got := range []error{listed, counted, made, moved, copied, deleted} {
			if status.Code(got) != want || strings.Contains(got.Error(), "secret") {
				t.Errorf("%v: got %v", err, got)
			}
		}
	}
}
