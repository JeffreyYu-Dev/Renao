package syncengine

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// Between two libraries, and between two drives.
func TestMoveToAnotherLibrary(t *testing.T) {
	for _, system := range []string{"", "APFS", "ExFAT"} {
		t.Run("to "+system, func(t *testing.T) {
			t.Parallel()
			db := newDatabase(t)
			from := newFolder(t, db)
			var to Folder
			if system == "" {
				to = newFolder(t, db)
			} else {
				to = folderOn(t, db, newDrive(t, system), "folder")
			}
			for name, content := range map[string]string{"d/x": "x", "d/in/y": "y", "stays": "stays"} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(from.Path, name)), 0o700); err != nil {
					t.Fatal(err)
				}
				writeBytes(t, from, name, []byte(content))
			}
			writeBytes(t, from, "d/.DS_Store", nil)
			g, _ := startGroup(t, db, nil, &from, &to)
			eventually(t, "both are known", func() bool { return state(g, from).Changes == 3 && state(g, to).Phase == Watching })
			g.freeSpace = func(*os.File) (int64, error) { return 1 << 40, nil } // the drive is a small one
			results, err := g.Move(t.Context(), []string{filepath.Join(from.Path, "d")}, to.Path)
			if err != nil || results[0].Problem != NoProblem || results[0].Now != filepath.Join(to.Path, "d") {
				t.Fatalf("got %+v, %v", results, err)
			}
			if got := disk(t, from.Path); !maps.Equal(got, map[string]string{"stays": "stays"}) {
				t.Errorf("left: %q", got)
			}
			got := disk(t, to.Path)
			// On exFAT, macOS keeps what's attached to a file in another one beside it.
			maps.DeleteFunc(got, func(name, _ string) bool { return isClutter(filepath.Base(name)) })
			if !maps.Equal(got, map[string]string{"d/x": "x", "d/in/y": "y"}) {
				t.Errorf("arrived: %q", got)
			}
			eventually(t, "the tables know", func() bool { return state(g, from).Changes == 1 && state(g, to).Changes == 2 })
		})
	}
}
