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
	"daemon/internal/session"
	"daemon/internal/syncengine"
)

type fakeHistory struct {
	path       string
	number     int
	err        error
	title, tag string
}

var deletedAt = time.Date(2026, 12, 1, 10, 4, 0, 0, time.UTC)

func (f *fakeHistory) History(_ context.Context, path string, each func([]syncengine.FileVersion) error) error {
	f.path = path
	return errors.Join(each([]syncengine.FileVersion{
		{ID: "w", Number: 2, Size: 5, CreatedAt: deletedAt, Device: "iMac", Newest: true},
		{ID: "v", Number: 1, Size: 4, CreatedAt: deletedAt, Device: "Mini", Title: "First", Tag: "sent", Branch: "b"},
	}), f.err)
}

func (f *fakeHistory) DeletedFiles(_ context.Context, each func(string, []syncengine.DeletedFile) error) error {
	return errors.Join(each("/a", []syncengine.DeletedFile{{ID: "f", Path: "d/x", Size: 5, DeletedAt: deletedAt, GoneAt: deletedAt.AddDate(0, 0, 30), Change: 8}}), f.err)
}

func (f *fakeHistory) Restore(_ context.Context, path string, number int) (int, error) {
	f.path, f.number = path, number
	return 7, f.err
}

func (f *fakeHistory) Edits(_ context.Context, path string) ([]syncengine.FileVersion, error) {
	f.path = path
	return []syncengine.FileVersion{{Size: 5, CreatedAt: deletedAt, Here: true},
		{ID: "w", Number: 2, Size: 6, CreatedAt: deletedAt, Device: "iMac", Newest: true, Parent: "v", Merged: "u"}}, f.err
}

func (f *fakeHistory) Open(_ context.Context, path string, number int) (string, error) {
	f.path, f.number = path, number
	return "/tmp/x", f.err
}

func (f *fakeHistory) Label(_ context.Context, path string, number int, title, tag *string) error {
	f.path, f.number, f.title, f.tag = path, number, "nil", "nil"
	if title != nil {
		f.title = *title
	}
	if tag != nil {
		f.tag = *tag
	}
	return f.err
}

func TestVersionCalls(t *testing.T) {
	fake := &fakeHistory{}
	client := daemonv1.NewHistoryServiceClient(dialAll(t, &fakeSession{}, nil, nil, fake, nil))
	at := deletedAt.Unix()
	edits, err := client.ListEdits(t.Context(), &daemonv1.ListEditsRequest{Path: "/a/x"})
	if want := (&daemonv1.ListEditsResponse{Versions: []*daemonv1.FileVersion{{Size: 5, CreatedAt: at, Here: true},
		{Id: "w", Number: 2, Size: 6, CreatedAt: at, Computer: "iMac", Newest: true, ParentId: "v", MergedId: "u"}}}); err != nil || !proto.Equal(edits, want) || fake.path != "/a/x" {
		t.Errorf("got %v, %v", edits, err)
	}
	opened, err := client.OpenVersion(t.Context(), &daemonv1.OpenVersionRequest{Path: "/a/y", Version: 3})
	if err != nil || opened.GetFile() != "/tmp/x" || fake.path != "/a/y" || fake.number != 3 {
		t.Errorf("got %v, %v", opened, err)
	}
	for _, test := range []struct {
		title, tag *string
		want       string
	}{{proto.String("Final"), nil, "Final nil"}, {nil, proto.String(""), "nil "}} {
		if _, err := client.NameVersion(t.Context(), &daemonv1.NameVersionRequest{Path: "/a/z", Version: 4, Title: test.title, Tag: test.tag}); err != nil ||
			fake.title+" "+fake.tag != test.want || fake.path != "/a/z" || fake.number != 4 {
			t.Errorf("got %q, %q, %v", fake.title, fake.tag, err)
		}
	}
	if _, err := client.NameVersion(t.Context(), &daemonv1.NameVersionRequest{Path: "/a/z", Version: 4}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("nothing to name: got %v", err)
	}
	for err, want := range map[error]codes.Code{
		syncengine.ErrNoSpace:                                 codes.ResourceExhausted,
		syncengine.ErrBadLabel:                                codes.InvalidArgument,
		fmt.Errorf("%w: secret-token", syncengine.ErrDamaged): codes.DataLoss,
	} {
		fake.err = err
		_, one := client.OpenVersion(t.Context(), &daemonv1.OpenVersionRequest{})
		_, two := client.NameVersion(t.Context(), &daemonv1.NameVersionRequest{Tag: proto.String("x")})
		_, three := client.ListEdits(t.Context(), &daemonv1.ListEditsRequest{})
		for _, got := range []error{one, two, three} {
			if status.Code(got) != want || strings.Contains(got.Error(), "secret") {
				t.Errorf("%v: got %v", err, got)
			}
		}
	}
}

func TestHistory(t *testing.T) {
	fake := &fakeHistory{}
	client := daemonv1.NewHistoryServiceClient(dialAll(t, &fakeSession{}, nil, nil, fake, nil))
	at := deletedAt.Unix()

	// Each returns the first part and how the stream ended.
	versions := func() (*daemonv1.ListVersionsResponse, error) {
		stream, err := client.ListVersions(t.Context(), &daemonv1.ListVersionsRequest{Path: "/a/x"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := stream.Recv()
		if err != nil {
			return got, err
		}
		_, err = stream.Recv()
		return got, err
	}
	deleted := func() (*daemonv1.ListDeletedResponse, error) {
		stream, err := client.ListDeleted(t.Context(), &daemonv1.ListDeletedRequest{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := stream.Recv()
		if err != nil {
			return got, err
		}
		_, err = stream.Recv()
		return got, err
	}
	got, end := versions()
	if want := (&daemonv1.ListVersionsResponse{Versions: []*daemonv1.FileVersion{
		{Number: 2, Size: 5, CreatedAt: at, Computer: "iMac", Newest: true, Id: "w"},
		{Number: 1, Size: 4, CreatedAt: at, Computer: "Mini", Title: "First", Tag: "sent", OtherEdit: true, Id: "v"},
	}}); end != io.EOF || !proto.Equal(got, want) || fake.path != "/a/x" {
		t.Errorf("got %v, %v of %s", got, end, fake.path)
	}
	list, end := deleted()
	if want := (&daemonv1.ListDeletedResponse{Folder: "/a", Files: []*daemonv1.DeletedFile{
		{Path: "d/x", Size: 5, DeletedAt: at, GoneAt: at + 30*24*60*60}}}); end != io.EOF || !proto.Equal(list, want) {
		t.Errorf("got %v, %v", list, end)
	}
	resp, err := client.Restore(t.Context(), &daemonv1.RestoreRequest{Path: "/a/y", Version: 3})
	if err != nil || resp.GetVersion() != 7 || fake.path != "/a/y" || fake.number != 3 {
		t.Errorf("got %v, %v after %+v", resp, err, fake)
	}

	for err, code := range map[error]codes.Code{
		syncengine.ErrNoFolder:                                 codes.NotFound,
		syncengine.ErrNoFile:                                   codes.NotFound,
		syncengine.ErrNoVersion:                                codes.NotFound,
		syncengine.ErrStillHere:                                codes.InvalidArgument,
		syncengine.ErrNotSent:                                  codes.FailedPrecondition,
		syncengine.ErrStillSyncing:                             codes.FailedPrecondition,
		syncengine.ErrTwoEdits:                                 codes.FailedPrecondition,
		syncengine.ErrNameTaken:                                codes.AlreadyExists,
		fmt.Errorf("%w: secret-token", syncengine.ErrNoAnswer): codes.FailedPrecondition,
		fmt.Errorf("%w: %w", syncengine.ErrNoAnswer, session.ErrSignedOut): codes.Unauthenticated,
	} {
		fake.err = err
		want := err.Error()
		switch {
		case code == codes.Unauthenticated:
			want = "not signed in"
		case errors.Is(err, syncengine.ErrNoAnswer):
			want = "can't reach the server"
		}
		_, one := versions()
		_, two := deleted()
		_, three := client.Restore(t.Context(), &daemonv1.RestoreRequest{})
		for _, got := range []error{one, two, three} {
			if status.Code(got) != code || status.Convert(got).Message() != want {
				t.Errorf("%v: got %v, want %v: %s", err, got, code, want)
			}
		}
	}
	fake.err = errors.New("secret-token")
	_, end = versions()
	wantInternal(t, end)
	_, err = client.Restore(t.Context(), &daemonv1.RestoreRequest{})
	wantInternal(t, err)
}
