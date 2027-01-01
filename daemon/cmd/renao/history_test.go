package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
)

type fakeHistory struct {
	daemonv1.UnimplementedHistoryServiceServer
	versions []*daemonv1.ListVersionsResponse
	deleted  []*daemonv1.ListDeletedResponse
	path     string // what it was asked about
	restored *daemonv1.RestoreRequest
	newest   int64
	named    *daemonv1.NameVersionRequest
	err      error
}

func (f *fakeHistory) ListVersions(req *daemonv1.ListVersionsRequest, stream grpc.ServerStreamingServer[daemonv1.ListVersionsResponse]) error {
	f.path = req.GetPath()
	for _, part := range f.versions {
		if err := stream.Send(part); err != nil {
			return err
		}
	}
	return f.err
}

func (f *fakeHistory) ListDeleted(_ *daemonv1.ListDeletedRequest, stream grpc.ServerStreamingServer[daemonv1.ListDeletedResponse]) error {
	for _, part := range f.deleted {
		if err := stream.Send(part); err != nil {
			return err
		}
	}
	return f.err
}

func (f *fakeHistory) Restore(_ context.Context, req *daemonv1.RestoreRequest) (*daemonv1.RestoreResponse, error) {
	f.restored = req
	return &daemonv1.RestoreResponse{Version: f.newest}, f.err
}

func (f *fakeHistory) NameVersion(_ context.Context, req *daemonv1.NameVersionRequest) (*daemonv1.NameVersionResponse, error) {
	f.named = req
	return &daemonv1.NameVersionResponse{}, f.err
}

func TestName(t *testing.T) {
	for title, want := range map[string]string{"Final draft": "Version 3 of a b is called Final draft now\n", "": "Version 3 of a b has no title now\n"} {
		fake := &fakeHistory{}
		got, _, err := try(t, &fakeDaemon{history: fake}, "name", "a b", "v3", title)
		if err != nil || got != want || fake.named.GetVersion() != 3 || fake.named.Title == nil || *fake.named.Title != title || fake.named.Tag != nil ||
			!filepath.IsAbs(fake.named.GetPath()) || !strings.HasSuffix(fake.named.GetPath(), "/a b") {
			t.Errorf("got %q, %v and asked %v", got, err, fake.named)
		}
	}
	fake := &fakeHistory{}
	if _, _, err := try(t, &fakeDaemon{history: fake}, "name", "a", "last", "x"); err == nil || !strings.Contains(err.Error(), "isn't a version") || fake.named != nil {
		t.Errorf("got %v", err)
	}
}

func TestHistory(t *testing.T) {
	at := time.Date(2026, 12, 31, 10, 4, 0, 0, time.Local).Unix()
	fake := &fakeHistory{versions: []*daemonv1.ListVersionsResponse{
		{Versions: []*daemonv1.FileVersion{
			{Number: 12, Size: 1_200_000, CreatedAt: at, Computer: "MacBook Pro", Newest: true},
			{Number: 11, Size: 5, CreatedAt: at - 60, Computer: "iMac", OtherEdit: true}}},
		{Versions: []*daemonv1.FileVersion{{Number: 3, CreatedAt: at - 24*60*60, Computer: "Mini\n", Title: "First draft", Tag: "sent"}}},
	}}
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	want := "v12  2026-12-31 10:04     1.2 MB  MacBook Pro, newest\n" +
		"v11  2026-12-31 10:03    5 bytes  iMac, the other edit\n" +
		"v3   2026-12-30 10:04    0 bytes  \"Mini\\n\", First draft, tag sent\n"
	if got, _, err := try(t, &fakeDaemon{history: fake}, "history", "Soil report.txt"); err != nil || got != want {
		t.Errorf("got %q, %v\nwant %q", got, err, want)
	}
	if want := filepath.Join(here, "Soil report.txt"); fake.path != want {
		t.Errorf("asked for %q, want %q", fake.path, want)
	}
}

func TestDeleted(t *testing.T) {
	now, day := time.Now().Unix(), int64(24*60*60)
	at := time.Unix(now, 0).Format("2006-01-02 15:04")
	fake := &fakeHistory{}
	if got, _, err := try(t, &fakeDaemon{history: fake}, "deleted"); err != nil || got != "Nothing was deleted in the last 30 days\n" {
		t.Errorf("got %q, %v", got, err)
	}
	file := func(path string, left int64) *daemonv1.DeletedFile {
		return &daemonv1.DeletedFile{Path: path, Size: 1000, DeletedAt: now, GoneAt: now + left}
	}
	fake.deleted = []*daemonv1.ListDeletedResponse{
		{Folder: "/a", Files: []*daemonv1.DeletedFile{file("d/one", 30*day+60), file("two", day+60)}},
		{Folder: "/a", Files: []*daemonv1.DeletedFile{file("three", 60)}},
		{Folder: "/b", Files: []*daemonv1.DeletedFile{file("four\x1b[2J", -60)}},
	}
	line := "  " + at + "     1.0 KB  "
	want := "/a\n" + line + "d/one, 30 days left\n" + line + "two, 1 day left\n" + line + "three, less than a day left\n" +
		"/b\n" + line + "\"four\\x1b[2J\", less than a day left\n"
	if got, _, err := try(t, &fakeDaemon{history: fake}, "deleted"); err != nil || got != want {
		t.Errorf("got %q, %v\nwant %q", got, err, want)
	}
}

func TestRestore(t *testing.T) {
	for _, test := range []struct {
		args    []string
		version int64 // what's asked for
		want    string
	}{
		{[]string{"Soil report.txt"}, 0, "Soil report.txt is back\n"},
		{[]string{"a", "3"}, 3, "a is as it was in version 3. That's version 7 now\n"},
		{[]string{"a", "v3"}, 3, "a is as it was in version 3. That's version 7 now\n"},
		{[]string{"a", "7"}, 7, "a is version 7\n"},
	} {
		fake := &fakeHistory{newest: 7}
		got, _, err := try(t, &fakeDaemon{history: fake}, append([]string{"restore"}, test.args...)...)
		if err != nil || got != test.want || fake.restored.GetVersion() != test.version || !filepath.IsAbs(fake.restored.GetPath()) ||
			!strings.HasSuffix(fake.restored.GetPath(), "/"+test.args[0]) {
			t.Errorf("%q: got %q, %v and asked %v", test.args, got, err, fake.restored)
		}
	}
	for _, version := range []string{"0", "-1", "x", "v", "99999999999", ""} {
		fake := &fakeHistory{}
		_, _, err := try(t, &fakeDaemon{history: fake}, "restore", "a", version)
		if version == "" { // as if there's none
			if err != nil {
				t.Error(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "isn't a version") || fake.restored != nil {
			t.Errorf("%q: got %v and asked %v", version, err, fake.restored)
		}
	}
	for err, want := range map[error]string{
		status.Error(codes.NotFound, "there's no such file"):       "there's no such file",
		status.Error(codes.Unauthenticated, "x"):                   "not signed in. Sign in with: renao login",
		status.Error(codes.FailedPrecondition, "it's too soon"):    "it's too soon",
		status.Error(codes.Unimplemented, "unknown service there"): "The daemon is too old for this. Update it.",
	} {
		for _, args := range [][]string{{"restore", "a"}, {"history", "a"}, {"deleted"}} {
			if _, _, got := try(t, &fakeDaemon{history: &fakeHistory{err: err}}, args...); got == nil || got.Error() != want {
				t.Errorf("%q: got %v, want %s", args, got, want)
			}
		}
	}
	if _, _, err := try(t, &fakeDaemon{}, "deleted"); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("an older daemon: got %v", err)
	}
}
