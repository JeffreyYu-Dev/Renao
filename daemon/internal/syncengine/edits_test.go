package syncengine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// edits returns what there is to choose from, as "f :v2@iMac s1:w@Mini", for each file.
func edits(t *testing.T, x index) string {
	t.Helper()
	rows, err := x.db.Query(`SELECT server_file, branch, version, device FROM edits WHERE folder_id = ? ORDER BY server_file, branch`, x.folder)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	last := ""
	for rows.Next() {
		var file, branch, version, device string
		if err := rows.Scan(&file, &branch, &version, &device); err != nil {
			t.Fatal(err)
		}
		if file != last {
			all, last = append(all, file), file
		}
		all = append(all, fmt.Sprintf("%s:%s@%s", branch, version, device))
	}
	return strings.Join(all, " ")
}

func TestEdits(t *testing.T) {
	db := newDatabase(t)
	x, other := newIndex(t, db, "/a"), newIndex(t, db, "/b")
	news := func(change int64, version string, branches ...Branch) Remote {
		r := remote(change, "f", version, "a")
		r.Device, r.Branches = "iMac", branches
		return r
	}
	hear := func(what string, r Remote, answered map[string]int64, want string) {
		t.Helper()
		if err := x.hear(t.Context(), []Remote{r}, answered); err != nil {
			t.Fatal(err)
		}
		if got := edits(t, x); got != want {
			t.Errorf("%s: got %q, want %q", what, got, want)
		}
	}
	mini, book := Branch{"s1", "w1", "Mini"}, Branch{"s2", "w2", "MacBook Pro"}
	open := func(branch string) bool {
		t.Helper()
		mine := rowAt(t, x, "a")
		mine.ServerFile, mine.ServerVersion, mine.Branch = "f", "v", branch
		if err := x.setRow(t.Context(), db, mine); err != nil {
			t.Fatal(err)
		}
		return rowAt(t, x, "a").Open
	}
	apply(t, x, update{save: []File{{Path: "a", Stat: Stat{Size: 3}, Change: Added}}})

	hear("none", news(3, "v2"), nil, "")
	hear("two side branches", news(4, "v2", mini, book), nil, "f :v2@iMac s1:w1@Mini s2:w2@MacBook Pro")
	for branch, want := range map[string]bool{"": false, "s1": true, "s2": true, "s3": false} {
		if got := open(branch); got != want {
			t.Errorf("%q is open: %v", branch, got)
		}
	}
	hear("one ended, and the main line went on", news(5, "v3", book), nil, "f :v3@iMac s2:w2@MacBook Pro")
	if open("s1") || !open("s2") {
		t.Error("the wrong one ended")
	}
	hear("old news", news(6, "v4", mini), map[string]int64{"f": 7}, "f :v3@iMac s2:w2@MacBook Pro")
	hear("another file", remote(7, "g", "x", "b"), nil, "f :v3@iMac s2:w2@MacBook Pro")
	if got := edits(t, other); got != "" {
		t.Errorf("another folder has %q", got)
	}
	hear("settled", news(8, "v5"), nil, "")
	if open("s2") {
		t.Error("it's still open")
	}
	hear("again", news(9, "v5", mini), nil, "f :v5@iMac s1:w1@Mini")
	gone := news(10, "v5", mini)
	gone.Deleted = true
	hear("deleted", gone, nil, "")

	// Nobody has to choose between versions of what doesn't sync.
	clutter := remote(11, "c", "x", "d/.DS_Store")
	clutter.Branches = []Branch{mini}
	hear("clutter", clutter, nil, "")
	if got := arrivals(t, x); slices.ContainsFunc(got, func(in incoming) bool { return in.FileID == "c" }) {
		t.Errorf("got %+v", got)
	}
	hear("the last", news(12, "v6", mini), nil, "f :v6@iMac s1:w1@Mini")
	if _, err := db.Exec(`DELETE FROM folders WHERE id = ?`, x.folder); err != nil {
		t.Fatal(err)
	}
	if got := edits(t, x); got != "" {
		t.Errorf("they're left without their folder: %q", got)
	}
}
