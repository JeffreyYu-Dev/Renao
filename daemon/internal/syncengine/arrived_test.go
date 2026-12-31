package syncengine

import (
	"fmt"
	"testing"

	"daemon/internal/chunks"
)

// known is a file here that the server has as version v1 at a, with "one" in it.
func known(change Change, path, from string) *row {
	return &row{File: File{ID: 1, Path: path, Stat: Stat{Size: 3, Inode: 7}, Change: change, MovedFrom: from},
		ServerFile: "f", ServerVersion: "v1", ContentID: chunks.Name{1}}
}

// beside is the same on an open side branch, and settled is on one that ended.
func beside(change Change, path, from string) *row {
	return known(change, path, from).with(func(r *row) { r.Branch, r.Open = "s", true })
}

func settled(change Change, path, from string) *row {
	return known(change, path, from).with(func(r *row) { r.Branch = "s" })
}

// joining is a new file here whose path the server has already, as f.
func joining(path string) *row {
	return &row{File: File{ID: 1, Path: path, Stat: Stat{Size: 3, Inode: 7}, Change: Added}, ServerFile: "f"}
}

func (r row) with(change func(r *row)) *row { change(&r); return &r }

func TestDecide(t *testing.T) {
	news := func(version, path string, content byte) incoming {
		return incoming{Remote: Remote{Change: 9, FileID: "f", VersionID: version, Path: path, Size: 3, ContentID: chunks.Name{content}}}
	}
	deleted := news("v1", "a", 1)
	deleted.Deleted = true
	deletedNewer := news("v2", "a", 2)
	deletedNewer.Deleted = true
	runs := news("v2", "a", 1)
	runs.Executable = true
	refused := func(r *row) { r.Waiting = Outdated }
	other := func(change Change, waiting Reason) *row {
		return &row{File: File{ID: 2, Path: "a", Change: change}, Waiting: waiting}
	}
	type result struct {
		do   action
		next row
		why  Reason
	}
	relabeled := func(r *row) result { return result{do: toRelabel, next: *r} }
	wait := func(why Reason) result { return result{do: toWait, why: why} }
	do := func(do action) result { return result{do: do} }

	for what, test := range map[string]struct {
		in          incoming
		mine, there *row
		want        result
	}{
		"deleted, never known": {deleted, nil, nil, do(toForget)},
		"deleted on both":      {deletedNewer, known(Deleted, "a", ""), nil, relabeled(&row{})},
		"deleted":              {deleted, known(None, "a", ""), nil, do(toDelete)},
		"deleted, moved here": {deleted, known(Moved, "b", "a"), nil,
			relabeled(&row{File: File{ID: 1, Path: "b", Stat: Stat{Size: 3, Inode: 7}, Change: Added}})},
		"deleted, moved and edited here": {deletedNewer, known(Edited, "b", "a").with(refused), nil,
			relabeled(&row{File: File{ID: 1, Path: "b", Stat: Stat{Size: 3, Inode: 7}, Change: Added}})},
		// Without contents to compare, it's sent even if somebody only saved it again.
		"deleted, edited here": {deleted, known(Edited, "a", ""), nil,
			relabeled(known(Edited, "a", "").with(func(r *row) { r.ContentID = chunks.Name{} }))},
		"a newer one deleted, edited here": {deletedNewer, known(Edited, "a", "").with(refused), nil,
			relabeled(known(Edited, "a", "").with(func(r *row) { r.ServerVersion, r.ContentID = "v2", chunks.Name{} }))},
		"deleted, and the edit goes up": {deleted, known(Edited, "a", "").with(func(r *row) { r.ContentID = chunks.Name{} }), nil, do(toForget)},

		"moved":                         {news("v1", "c", 1), known(None, "a", ""), nil, do(toMove)},
		"moved, edited here":            {news("v1", "c", 1), known(Edited, "a", ""), nil, do(toMove)},
		"moved, with a newer version":   {news("v2", "c", 2), known(None, "a", ""), nil, do(toMove)},
		"moved on both":                 {news("v1", "c", 1), known(Moved, "b", "a"), nil, relabeled(known(Moved, "b", "c"))},
		"moved on both to the same":     {news("v1", "c", 1), known(Moved, "c", "a"), nil, relabeled(known(None, "c", ""))},
		"moved to the same, and edited": {news("v1", "c", 1), known(Edited, "c", "a"), nil, relabeled(known(Edited, "c", ""))},
		"moved, deleted here":           {news("v1", "c", 1), known(Deleted, "a", ""), nil, wait(Queued)},

		"the same again": {news("v2", "a", 1), known(None, "a", ""), nil, relabeled(known(None, "a", "").with(func(r *row) { r.ServerVersion = "v2" }))},
		"the same again, edited here": {news("v2", "a", 1), known(Edited, "a", "").with(refused), nil,
			relabeled(known(Edited, "a", "").with(func(r *row) { r.ServerVersion = "v2" }))},
		"the same again, deleted here": {news("v2", "a", 1), known(Deleted, "a", "").with(refused), nil,
			relabeled(known(Deleted, "a", "").with(func(r *row) { r.ServerVersion = "v2" }))},
		"the same again, too large here": {news("v2", "a", 1), known(Edited, "a", "").with(func(r *row) { r.Waiting = TooLarge }), nil,
			relabeled(known(Edited, "a", "").with(func(r *row) { r.ServerVersion, r.Waiting = "v2", TooLarge }))},

		"edited":                           {news("v2", "a", 2), known(None, "a", ""), nil, do(toDownload)},
		"only executable":                  {runs, known(None, "a", ""), nil, do(toDownload)},
		"edited, moved here":               {news("v2", "a", 2), known(Moved, "b", "a"), nil, do(toDownload)},
		"edited on both":                   {news("v2", "a", 2), known(Edited, "a", ""), nil, wait(Queued)},
		"edited on both, refused":          {news("v2", "a", 2), known(Edited, "a", "").with(refused), nil, wait(Outdated)},
		"edited on both, unreadable":       {news("v2", "a", 2), known(Edited, "a", "").with(func(r *row) { r.Waiting = Unreadable }), nil, wait(Outdated)},
		"edited, deleted here":             {news("v2", "a", 2), known(Deleted, "a", ""), known(Deleted, "a", ""), do(toDownload)},
		"edited, deleted here, moved":      {news("v2", "a", 2), known(Deleted, "b", "a"), nil, do(toDownload)},
		"edited, deleted here, name taken": {news("v2", "a", 2), known(Deleted, "b", "a"), other(None, ""), wait(NameTaken)},

		// Its path was taken on the server, so it's about to go up as an edit of that file.
		"taken":          {news("v1", "a", 1), joining("a"), joining("a"), wait(Queued)},
		"taken, deleted": {deleted, joining("a"), nil, relabeled(&row{File: joining("a").File})},
		"taken, moved":   {news("v1", "c", 1), joining("a"), nil, relabeled(&row{File: joining("a").File})},

		"side, the main line":                  {news("v2", "a", 2), beside(None, "a", ""), nil, do(toForget)},
		"side, edited here":                    {news("v2", "a", 2), beside(Edited, "a", ""), nil, do(toForget)},
		"side, moved here":                     {news("v2", "a", 2), beside(Moved, "b", "a"), nil, do(toForget)},
		"side, deleted here":                   {news("v2", "a", 2), beside(Deleted, "a", ""), beside(Deleted, "a", ""), do(toForget)},
		"side, moved there":                    {news("v2", "c", 2), beside(None, "a", ""), nil, do(toMove)},
		"side, moved there, edited here":       {news("v2", "c", 2), beside(Edited, "a", ""), nil, do(toMove)},
		"side, moved on both":                  {news("v2", "c", 2), beside(Moved, "b", "a"), nil, relabeled(beside(Moved, "b", "c"))},
		"side, moved on both to the same":      {news("v2", "c", 2), beside(Moved, "c", "a"), nil, relabeled(beside(None, "c", ""))},
		"side, settled":                        {news("v3", "a", 2), settled(None, "a", ""), nil, relabeled(known(None, "a", ""))},
		"side, settled with the same contents": {news("v3", "a", 1), settled(None, "a", ""), nil, relabeled(known(None, "a", ""))},
		"side, settled, edited here":           {news("v3", "a", 2), settled(Edited, "a", ""), nil, relabeled(known(Edited, "a", ""))},
		"side, settled, moved there":           {news("v3", "c", 2), settled(None, "a", ""), nil, relabeled(known(None, "a", ""))},
		"side, settled, then deleted":          {deletedNewer, settled(None, "a", ""), nil, relabeled(known(None, "a", ""))},
		"side, settled, deleted here":          {news("v3", "a", 2), settled(Deleted, "a", ""), nil, relabeled(known(Deleted, "a", ""))},

		"nothing new":                    {news("v1", "a", 1), known(None, "a", ""), nil, do(toForget)},
		"nothing new, edited here":       {news("v1", "a", 1), known(Edited, "a", ""), nil, do(toForget)},
		"nothing new, moved here":        {news("v1", "a", 1), known(Moved, "b", "a"), nil, do(toForget)},
		"nothing new, deleted here":      {news("v1", "a", 1), known(Deleted, "a", ""), nil, wait(Queued)},
		"new":                            {news("v1", "a", 1), nil, nil, do(toDownload)},
		"new, another goes up":           {news("v1", "a", 1), nil, other(Added, ""), wait(Queued)},
		"new, another is on its way":     {news("v1", "a", 1), nil, other(None, "").with(func(r *row) { r.Asked = Moved }), wait(Queued)},
		"new, another's delete goes up":  {news("v1", "a", 1), nil, other(Deleted, ""), wait(Queued)},
		"new, another is there":          {news("v1", "a", 1), nil, other(None, ""), wait(NameTaken)},
		"new, another was refused again": {news("v1", "a", 1), nil, other(Moved, NameTaken).with(func(r *row) { r.Asked = Moved }), wait(NameTaken)},
		"new, another was refused there": {news("v1", "a", 1), nil, other(Added, NameTaken), wait(NameTaken)},
	} {
		check := func(what string, mine *row, want result) {
			t.Helper()
			var got result
			if got.do, got.next, got.why = decide(test.in, mine, test.there); got != want {
				t.Errorf("%s:\ngot  %+v\nwant %+v", what, got, want)
			}
		}
		check(what, test.mine, test.want)
		if test.mine != nil {
			check(what+", being sent", test.mine.with(func(r *row) { r.Sending = true }), wait(Queued))
			for _, asked := range []Change{Moved, Deleted} {
				want := wait(Queued)
				if test.mine.Waiting != "" { // the last answer is here, and only an earlier one was lost
					if want = test.want; want.next.ServerFile != "" {
						want.next.Asked = asked
					}
				}
				check(fmt.Sprint(what, ", asked: ", asked), test.mine.with(func(r *row) { r.Asked = asked }), want)
			}
		}
	}
}

// Doing what it says always comes to an end, and then both sides agree, or something waits.
func TestDecideEnds(t *testing.T) {
	var mines, theres []*row
	mines, theres = append(mines, nil), append(theres, nil)
	for _, change := range []Change{None, Edited, Moved, Deleted} {
		for _, where := range [][2]string{{"a", ""}, {"b", "a"}, {"c", "a"}} {
			if (change == Moved && where[1] == "") || (change == None && where[1] != "") {
				continue
			}
			for _, waiting := range []Reason{"", Outdated, NameTaken, Failing} {
				for _, one := range []*row{known(change, where[0], where[1]), beside(change, where[0], where[1]), settled(change, where[0], where[1])} {
					mines = append(mines, one.with(func(r *row) { r.Waiting = waiting }))
				}
			}
		}
	}
	for _, path := range []string{"a", "b"} {
		for _, waiting := range []Reason{"", Outdated, Failing} {
			mines = append(mines, joining(path).with(func(r *row) { r.Waiting = waiting }))
		}
	}
	for _, change := range []Change{None, Added, Edited, Moved, Deleted} {
		for _, waiting := range []Reason{"", NameTaken} {
			theres = append(theres, &row{File: File{ID: 2, Change: change}, Waiting: waiting})
		}
	}
	tried := 0
	for i := range 48 {
		in := incoming{Remote: Remote{Change: 9, FileID: "f", VersionID: "v1", Path: []string{"a", "b", "c"}[i%3], Size: 3, ContentID: chunks.Name{1}}}
		if i/3%2 == 1 {
			in.VersionID = "v2"
		}
		if i/6%2 == 1 {
			in.VersionID, in.ContentID = "v2", chunks.Name{2}
		}
		if i/12%2 == 1 {
			in.VersionID, in.Executable = "v2", true
		}
		in.Deleted = i/24 == 1
		for _, mine := range mines {
			for _, there := range theres {
				tried++
				what := fmt.Sprintf("%+v\nmine %+v\nthere %+v", in.Remote, mine, there)
				now, last := mine, toMove
				for step := 1; last != toForget && last != toWait; step++ {
					if step > 5 {
						t.Fatalf("no end after 5 steps: %s", what)
					}
					var next row
					switch last, next, _ = decide(in, now, there); last {
					case toRelabel:
						if now = &next; next.ServerFile == "" {
							now = nil // it's no file of the server's anymore
						}
					case toMove:
						now = now.with(func(r *row) { r.Path = in.Path })
					case toDelete:
						now = nil
					case toDownload:
						got := row{File: File{ID: 1, Path: in.Path, Change: None}}
						if now != nil && now.Change != Deleted {
							got = *now
						}
						got.ServerFile, got.ServerVersion, got.ContentID, got.ServerExecutable = "f", in.VersionID, in.ContentID, in.Executable
						got.Branch, got.Open = "", false
						now = &got
					}
				}
				if last == toWait || now == nil || now.Change == Edited {
					continue
				}
				if now.Branch != "" { // it stays there until somebody settles it, but at the same path
					if !now.Open || last != toForget || now.Change != Deleted && now.MovedFrom != in.Path && (now.MovedFrom != "" || now.Path != in.Path) {
						t.Fatalf("on a side branch, it ends with %+v: %s", now, what)
					}
					continue
				}
				if in.Deleted || now.ServerVersion != in.VersionID || now.ContentID != in.ContentID || now.ServerExecutable != in.Executable ||
					now.MovedFrom != in.Path && (now.MovedFrom != "" || now.Path != in.Path) {
					t.Fatalf("it ends with %+v: %s", now, what)
				}
			}
		}
	}
	if tried < 10_000 {
		t.Errorf("only %d were tried", tried)
	}
}
