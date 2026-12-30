package syncengine

import (
	"reflect"
	"testing"
)

// stat makes a Stat that differs from that of every other n.
func stat(n int64) Stat { return Stat{Size: n, ModifiedNS: n, Inode: n} }

func TestCompare(t *testing.T) {
	type (
		files  = []File
		folder = map[string]entry
		dirs   = map[string]map[string]entry
	)
	dir := entry{dir: true}
	file := func(n int64) entry { return entry{stat: stat(n)} }
	busy := func(n int64) entry { return entry{stat: stat(n), busy: true} }
	edited := func(inode int64) Stat { return Stat{Size: 99, ModifiedNS: 99, Inode: inode} }

	for _, test := range []struct {
		name  string
		files files
		dirs  dirs
		want  update
	}{
		{"nothing", nil, dirs{"": {}}, update{}},
		{"the same", files{{1, "a", stat(1), None, ""}}, dirs{"": {"a": file(1)}}, update{}},
		{"still added", files{{1, "a", stat(1), Added, ""}}, dirs{"": {"a": file(1)}}, update{}},
		{"new", nil, dirs{"": {"b": file(2), "a": file(1)}},
			update{save: files{{0, "a", stat(1), Added, ""}, {0, "b", stat(2), Added, ""}}}},
		{"new, in a folder", nil, dirs{"": {"d": dir}, "d": {"a": file(1)}},
			update{save: files{{0, "d/a", stat(1), Added, ""}}}},

		{"edited", files{{1, "a", stat(1), None, ""}}, dirs{"": {"a": {stat: edited(1)}}},
			update{save: files{{1, "a", edited(1), Edited, ""}}}},
		{"added, then edited", files{{1, "a", stat(1), Added, ""}}, dirs{"": {"a": {stat: edited(1)}}},
			update{save: files{{1, "a", edited(1), Added, ""}}}},
		{"moved, then edited", files{{1, "b", stat(1), Moved, "a"}}, dirs{"": {"b": {stat: edited(1)}}},
			update{save: files{{1, "b", edited(1), Edited, "a"}}}},
		{"deleted, then back", files{{1, "a", stat(1), Deleted, ""}}, dirs{"": {"a": file(1)}},
			update{save: files{{1, "a", stat(1), Edited, ""}}}},

		{"deleted", files{{1, "a", stat(1), None, ""}}, dirs{"": {}},
			update{save: files{{1, "a", stat(1), Deleted, ""}}}},
		{"still deleted", files{{1, "a", stat(1), Deleted, ""}}, dirs{"": {}}, update{}},
		{"added, then deleted", files{{1, "a", stat(1), Added, ""}}, dirs{"": {}}, update{remove: []int64{1}}},
		{"moved, then deleted", files{{1, "b", stat(1), Moved, "a"}}, dirs{"": {}},
			update{save: files{{1, "b", stat(1), Deleted, "a"}}}},

		{"moved", files{{1, "a", stat(1), None, ""}}, dirs{"": {"b": file(1)}},
			update{save: files{{1, "b", stat(1), Moved, "a"}}}},
		{"added, then moved", files{{1, "a", stat(1), Added, ""}}, dirs{"": {"b": file(1)}},
			update{save: files{{1, "b", stat(1), Added, ""}}}},
		{"edited, then moved", files{{1, "a", stat(1), Edited, ""}}, dirs{"": {"b": file(1)}},
			update{save: files{{1, "b", stat(1), Edited, "a"}}}},
		{"moved again", files{{1, "b", stat(1), Moved, "a"}}, dirs{"": {"c": file(1)}},
			update{save: files{{1, "c", stat(1), Moved, "a"}}}},
		{"moved back", files{{1, "b", stat(1), Moved, "a"}}, dirs{"": {"a": file(1)}},
			update{save: files{{1, "a", stat(1), None, ""}}}},
		{"edited, then moved back", files{{1, "b", stat(1), Edited, "a"}}, dirs{"": {"a": file(1)}},
			update{save: files{{1, "a", stat(1), Edited, ""}}}},
		{"moved and edited at once", files{{1, "a", stat(1), None, ""}}, dirs{"": {"b": {stat: edited(1)}}},
			update{save: files{{1, "a", stat(1), Deleted, ""}, {0, "b", edited(1), Added, ""}}}},
		{"a deleted file isn't moved", files{{1, "a", stat(1), Deleted, ""}}, dirs{"": {"b": file(1)}},
			update{save: files{{0, "b", stat(1), Added, ""}}}},
		{"only the capitals", files{{1, "photo.jpg", stat(1), None, ""}}, dirs{"": {"Photo.jpg": file(1)}},
			update{save: files{{1, "Photo.jpg", stat(1), Moved, "photo.jpg"}}}},
		{"a folder is renamed",
			files{{1, "a/x", stat(1), None, ""}, {2, "a/y", stat(2), None, ""}, {3, "a/s/z", stat(3), None, ""}},
			dirs{"": {"b": dir}, "b": {"x": file(1), "y": file(2), "s": dir}, "b/s": {"z": file(3)}},
			update{save: files{{3, "b/s/z", stat(3), Moved, "a/s/z"}, {1, "b/x", stat(1), Moved, "a/x"}, {2, "b/y", stat(2), Moved, "a/y"}}}},
		{"equal except for the inode",
			files{{1, "a", Stat{Size: 5, Inode: 1}, None, ""}, {2, "b", Stat{Size: 5, Inode: 2}, None, ""}},
			dirs{"": {"c": {stat: Stat{Size: 5, Inode: 2}}, "d": {stat: Stat{Size: 5, Inode: 1}}}},
			update{save: files{{2, "c", Stat{Size: 5, Inode: 2}, Moved, "b"}, {1, "d", Stat{Size: 5, Inode: 1}, Moved, "a"}}}},
		{"two files swap names", files{{1, "a", stat(1), None, ""}, {2, "b", stat(2), None, ""}},
			dirs{"": {"a": file(2), "b": file(1)}},
			update{save: files{{1, "a", stat(2), Edited, ""}, {2, "b", stat(1), Edited, ""}}}},
		{"one is renamed over another", files{{1, "a", stat(1), None, ""}, {2, "b", stat(2), None, ""}},
			dirs{"": {"b": file(1)}},
			update{save: files{{1, "a", stat(1), Deleted, ""}, {2, "b", stat(1), Edited, ""}}}},

		{"busy", files{{1, "a", stat(1), None, ""}}, dirs{"": {"a": busy(2), "b": busy(3)}},
			update{again: []string{"a", "b"}}},
		{"moved, but still busy", files{{1, "a", stat(1), None, ""}}, dirs{"": {"b": busy(1)}},
			update{again: []string{"a", "b"}}},

		{"a folder is now a file", files{{1, "a/x", stat(1), None, ""}}, dirs{"": {"a": file(2)}},
			update{save: files{{0, "a", stat(2), Added, ""}, {1, "a/x", stat(1), Deleted, ""}}}},
		{"a file is now a folder", files{{1, "a", stat(1), None, ""}}, dirs{"": {"a": dir}, "a": {"x": file(2)}},
			update{save: files{{1, "a", stat(1), Deleted, ""}, {0, "a/x", stat(2), Added, ""}}}},
		{"nothing was listed", files{{1, "a", stat(1), None, ""}}, nil, update{}},
		{"its folder wasn't listed", files{{1, "a/x", stat(1), None, ""}, {2, "a/b/y", stat(2), None, ""}},
			dirs{"": {"a": dir}}, update{}},
		{"a folder far above is gone", files{{1, "a/b/c", stat(1), None, ""}}, dirs{"": folder{}},
			update{save: files{{1, "a/b/c", stat(1), Deleted, ""}}}},
		{"only the folder between is gone", files{{1, "a/b/c", stat(1), None, ""}}, dirs{"a": folder{}},
			update{save: files{{1, "a/b/c", stat(1), Deleted, ""}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := compare(test.files, look{dirs: test.dirs}); !reflect.DeepEqual(got, test.want) {
				t.Errorf("got  %+v\nwant %+v", got, test.want)
			}
		})
	}
}
