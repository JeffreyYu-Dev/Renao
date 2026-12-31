package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
)

type fakeLibraries struct {
	daemonv1.UnimplementedLibraryServiceServer
	list    []*daemonv1.Library
	err     error
	answer  *daemonv1.ConnectLibraryResponse
	library string
	folder  string
}

func (f *fakeLibraries) ListLibraries(context.Context, *daemonv1.ListLibrariesRequest) (*daemonv1.ListLibrariesResponse, error) {
	return &daemonv1.ListLibrariesResponse{Libraries: f.list}, f.err
}

func (f *fakeLibraries) ConnectLibrary(_ context.Context, req *daemonv1.ConnectLibraryRequest) (*daemonv1.ConnectLibraryResponse, error) {
	f.library, f.folder = req.GetLibraryId(), req.GetFolder()
	return f.answer, nil
}

var some = []*daemonv1.Library{
	{Id: "id-1", Name: "Documents", Folder: "/Users/ada/Documents"},
	{Id: "id-2", Name: "Projects"},
	{Id: "id-3", Name: "Old things", Folder: "/a\nb"},
	{Id: "id-4", Name: "Documents"},
	{Id: "id-5", Name: "x\x1b[31m"},
}

func TestLibraries(t *testing.T) {
	const want = `Documents    id-1  /Users/ada/Documents
Projects     id-2  not on this computer
Old things   id-3  "/a\nb"
Documents    id-4  not on this computer
"x\x1b[31m"  id-5  not on this computer
`
	if printed, _, err := try(t, &fakeDaemon{libraries: &fakeLibraries{list: some}}, "libraries"); err != nil || printed != want {
		t.Errorf("got %s, %v, want %s", printed, err, want)
	}
	const none = "No libraries yet. Choose a folder in the app\n"
	if printed, _, err := try(t, &fakeDaemon{libraries: &fakeLibraries{}}, "libraries"); err != nil || printed != none {
		t.Errorf("got %q, %v", printed, err)
	}
}

func TestConnect(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		args                  []string
		library, folder, says string
	}{
		{[]string{"Projects"}, "id-2", "", "Projects syncs with /f\n"},
		{[]string{"Old things", "/x y"}, "id-3", "/x y", "Old things syncs with /f\n"},
		{[]string{"id-4", "work"}, "id-4", filepath.Join(here, "work"), "Documents syncs with /f\n"},
	} {
		fake := &fakeLibraries{list: some, answer: &daemonv1.ConnectLibraryResponse{Folder: "/f"}}
		printed, _, err := try(t, &fakeDaemon{libraries: fake}, append([]string{"connect"}, test.args...)...)
		if err != nil || printed != test.says || fake.library != test.library || fake.folder != test.folder {
			t.Errorf("%q: got %q, %v, and asked for %s in %q", test.args, printed, err, fake.library, fake.folder)
		}
	}
}

func TestConnectProblems(t *testing.T) {
	for _, test := range []struct {
		library string
		answer  *daemonv1.ConnectLibraryResponse
		want    string
	}{
		{"Projekts", nil, `there's no library "Projekts". See: renao libraries`},
		{"Documents", nil, `2 libraries are called "Documents". Use the id. See: renao libraries`},
		{"Projects", &daemonv1.ConnectLibraryResponse{Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_NOT_FOUND},
			`there's no library "Projects". See: renao libraries`},
		{"Projects", &daemonv1.ConnectLibraryResponse{Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_CANT_OPEN, Folder: "/x"},
			"can't open /x"},
		{"Projects", &daemonv1.ConnectLibraryResponse{Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_OVERLAPS, Folder: "/a/b", OtherFolder: "/a"},
			"/a/b is inside or around /a, which already syncs"},
		{"Projects", &daemonv1.ConnectLibraryResponse{Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_ALREADY_HERE, OtherFolder: "/a"},
			"Projects already syncs with /a"},
		{"Projects", &daemonv1.ConnectLibraryResponse{Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_NEEDS_FOLDER},
			"choose a folder for it: renao connect <library> <folder>"},
		{"Projects", &daemonv1.ConnectLibraryResponse{Problem: 99}, "that didn't work. The daemon's log says why"},
	} {
		printed, _, err := try(t, &fakeDaemon{libraries: &fakeLibraries{list: some, answer: test.answer}}, "connect", test.library)
		if err == nil || err.Error() != test.want || printed != "" {
			t.Errorf("%s, %v: got %q, %v", test.library, test.answer, printed, err)
		}
	}
}

func TestLibrariesFail(t *testing.T) {
	for _, args := range [][]string{{"libraries"}, {"connect", "Projects"}} {
		for _, test := range []struct {
			fake *fakeDaemon
			want string
		}{
			{&fakeDaemon{libraries: &fakeLibraries{err: status.Error(codes.Unauthenticated, "x")}}, "not signed in. Sign in with: renao login"},
			{&fakeDaemon{libraries: &fakeLibraries{err: status.Error(codes.FailedPrecondition, "can't reach the server")}}, "can't reach the server"},
			{&fakeDaemon{}, "The daemon is too old for this. Update it."},
		} {
			if _, _, err := try(t, test.fake, args...); err == nil || err.Error() != test.want {
				t.Errorf("%q: got %v, want %s", args, err, test.want)
			}
		}
	}
}
