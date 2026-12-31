package files

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"uuid"
)

var pruneNow = time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)

// written reads "1@60 2@60<1 3@59<2+1!": number, how many days ago it was made, what it was made from, what it
// merged, and ! if it's needed. Each was replaced a minute after it was made.
func written(t *testing.T, text string) (versions []oldVersion) {
	t.Helper()
	byNumber := map[int]uuid.UUID{}
	for i, one := range strings.Fields(text) {
		v := oldVersion{id: uuid.New(), needed: strings.HasSuffix(one, "!")}
		one = strings.TrimSuffix(one, "!")
		one, merged, _ := strings.Cut(one, "+")
		one, parent, _ := strings.Cut(one, "<")
		var days, from int
		if _, err := fmt.Sscanf(one, "%d@%d", &v.number, &days); err != nil {
			t.Fatal(one, err)
		}
		for text, into := range map[string]*uuid.UUID{parent: &v.parent, merged: &v.merged} {
			if text != "" {
				fmt.Sscan(text, &from)
				*into = byNumber[from]
			}
		}
		v.made = pruneNow.AddDate(0, 0, -days).Add(time.Duration(i) * time.Second)
		if !v.needed {
			v.replaced = v.made.Add(time.Minute)
		}
		byNumber[v.number] = v.id
		versions = append(versions, v)
	}
	return versions
}

// afterPrune returns what's left, as "2 3<2+1".
func afterPrune(versions []oldVersion, gone map[uuid.UUID]bool) string {
	numbers, changed := map[uuid.UUID]int{}, map[uuid.UUID]oldVersion{}
	for _, v := range versions {
		numbers[v.id] = v.number
	}
	for _, v := range rejoin(versions, gone) {
		changed[v.id] = v
	}
	var left []string
	for _, v := range versions {
		if gone[v.id] {
			continue
		}
		if next, ok := changed[v.id]; ok {
			v = next
		}
		one := fmt.Sprint(v.number)
		if v.parent != uuid.Nil() {
			one += fmt.Sprintf("<%d", numbers[v.parent])
		}
		if v.merged != uuid.Nil() {
			one += fmt.Sprintf("+%d", numbers[v.merged])
		}
		left = append(left, one)
	}
	return strings.Join(left, " ")
}

func TestPrune(t *testing.T) {
	for _, test := range []struct{ what, versions, want string }{
		{"none", "", ""},
		{"only one", "1@90!", "1"},
		{"the last of each day", "1@60 2@60<1 3@60<2 4@59<3 5@59<4 6@1<5!", "3 5<3 6<5"},
		{"new ones all stay", "1@29 2@29<1 3@29<2!", "1 2<1 3<2"},
		{"old and new", "1@31 2@31<1 3@29<2 4@29<3 5@0<4!", "2 3<2 4<3 5<4"},
		{"named", "1@60 2@60<1! 3@60<2 4@60<3 5@1<4!", "2 4<2 5<4"},
		{"the newest is old", "1@60 2@60<1!", "2"},
		{"an open side branch", "1@61 2@60<1 3@60<1! 4@60<2 5@1<4!", "1 3<1 4<1 5<4"},
		{"two lines from the first version", "1@60 2@60<1! 3@60<1!", "1 2<1 3<1"},
		{"two lines from it, further on", "1@60 2@60<1 3@60<1 4@60<2! 5@60<3!", "1 4<1 5<1"},
		{"a merge stays", "1@61 2@60<1 3@59<1 4@58<2+3 5@1<4!", "1 2<1 3<1 4<2+3 5<4"},
		{"a merge goes", "1@62 2@61<1 3@60<1 4@59<2+3 5@59<4 6@1<5!", "1 2<1 3<1 5<2+3 6<5"},
		{"a merged branch goes", "1@61 2@60<1 3@60<1 4@60<2+3 5@1<4!", "1 4<1 5<4"},
		{"part of a merged branch", "1@61 2@60<1 3@59<1 4@58<3 5@58<2+4 6@1<5!", "1 2<1 3<1 5<2+3 6<5"},
		{"two merges go", "1@64 2@63<1 3@62<1 4@61<1 5@60<2+3 6@60<5+4 7@60<6 8@1<7!", "1 2<1 3<1 4<1 7<2+4 8<7"},
		{"a given up branch", "1@61 2@60<1 3@59<1 4@59<3 5@1<2!", "1 2<1 4<1 5<2"},
		{"joined without knowing any", "1@60 2@60 3@60<1+2 4@60<3!", "4"},
	} {
		versions := written(t, test.versions)
		if got := afterPrune(versions, prune(versions, pruneNow.AddDate(0, 0, -30))); got != test.want {
			t.Errorf("%s: got %q, want %q", test.what, got, test.want)
		}
	}
	// A version that was the newest for long is only old since a newer one came.
	versions := written(t, "1@90 2@90<1 3@2<2!")
	versions[0].replaced = pruneNow.AddDate(0, 0, -29)
	if got := afterPrune(versions, prune(versions, pruneNow.AddDate(0, 0, -30))); got != "1 2<1 3<2" {
		t.Errorf("replaced not long ago: got %q", got)
	}
}

// Every version that's left leads back as before, but for what's gone, and there are no more first ones.
func TestPruneRandom(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 0))
		var versions []oldVersion
		for i := range 1 + r.IntN(25) {
			v := oldVersion{id: uuid.New(), number: i + 1, needed: r.IntN(6) == 0}
			if i > 0 && r.IntN(12) > 0 {
				v.parent = versions[max(0, i-1-r.IntN(3))].id
				if r.IntN(4) == 0 {
					if v.merged = versions[r.IntN(i)].id; v.merged == v.parent {
						v.merged = uuid.Nil()
					}
				}
			}
			v.made = pruneNow.AddDate(0, 0, i/5-32)
			if r.IntN(10) > 0 {
				v.replaced = v.made.Add(time.Hour)
			}
			versions = append(versions, v)
		}
		gone := prune(versions, pruneNow.AddDate(0, 0, -30))
		now := map[uuid.UUID]*oldVersion{}
		for i := range versions {
			if !gone[versions[i].id] {
				now[versions[i].id] = &versions[i]
			}
		}
		for _, v := range rejoin(versions, gone) {
			now[v.id] = &v
		}
		before := map[uuid.UUID]*oldVersion{}
		roots := func(at map[uuid.UUID]*oldVersion) (n int) {
			for _, v := range at {
				if v.parent == uuid.Nil() {
					n++
				}
			}
			return n
		}
		for i := range versions {
			before[versions[i].id] = &versions[i]
		}
		if roots(now) > roots(before) {
			t.Fatalf("seed %d: there were %d first versions, and now %d", seed, roots(before), roots(now))
		}
		for id, v := range now {
			was := lineage(before, id)
			for _, to := range []uuid.UUID{v.parent, v.merged} {
				if to != uuid.Nil() && (now[to] == nil || !was[to]) {
					t.Fatalf("seed %d: version %d refers to one that's gone, or that it never came from", seed, v.number)
				}
			}
			if v.merged != uuid.Nil() && v.merged == v.parent {
				t.Fatalf("seed %d: version %d merged what it was made from", seed, v.number)
			}
			// Along the parents, exactly those that stayed.
			var want, got []int
			for at := before[id]; at != nil; at = before[at.parent] {
				if now[at.id] != nil {
					want = append(want, at.number)
				}
			}
			for at := v; at != nil; at = now[at.parent] {
				got = append(got, at.number)
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("seed %d: version %d leads back over %v, want %v", seed, v.number, got, want)
			}
		}
	}
}
