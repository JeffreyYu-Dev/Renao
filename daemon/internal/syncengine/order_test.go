package syncengine

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
)

func moveOf(id int64, from, to string) moving {
	return moving{in: incoming{Remote: Remote{Path: to}}, mine: row{File: File{ID: id, Path: from}}}
}

func TestMoveOrder(t *testing.T) {
	for what, test := range map[string]struct {
		moves   []moving
		others  map[string]int64
		want    []string
		blocked []int64
	}{
		"one":          {[]moving{moveOf(1, "a", "b")}, nil, []string{"1 to b"}, nil},
		"a chain":      {[]moving{moveOf(1, "a", "b"), moveOf(2, "b", "c")}, nil, []string{"2 to c", "1 to b"}, nil},
		"two swap":     {[]moving{moveOf(1, "a", "b"), moveOf(2, "b", "a")}, nil, []string{"1 to b with 2"}, nil},
		"blocked":      {[]moving{moveOf(1, "a", "b"), moveOf(2, "c", "a")}, map[string]int64{"b": 9}, nil, []int64{1, 2}},
		"to its place": {[]moving{moveOf(1, "a", "a")}, nil, []string{"1 to a"}, nil},
	} {
		holders := map[string]int64{}
		maps.Copy(holders, test.others)
		for _, m := range test.moves {
			holders[m.mine.Path] = m.mine.ID
		}
		steps, blocked := order(test.moves, holders)
		var got []string
		for _, s := range steps {
			text := fmt.Sprintf("%d to %s", s.file.mine.ID, s.file.in.Path)
			if s.with != nil {
				text += fmt.Sprintf(" with %d", s.with.mine.ID)
			}
			got = append(got, text)
		}
		var left []int64
		for _, m := range blocked {
			left = append(left, m.mine.ID)
		}
		slices.Sort(left)
		if !slices.Equal(got, test.want) || !slices.Equal(left, test.blocked) {
			t.Errorf("%s: got %q, blocked %v, want %q, %v", what, got, left, test.want, test.blocked)
		}
	}
}

// Doing the steps one after another on a simple model gives what was asked for, and never
// puts a file over another.
func TestMoveOrderRandom(t *testing.T) {
	circles := 0
	for seed := range uint64(5000) {
		r := rand.New(rand.NewPCG(seed, 0))
		names := r.Perm(12)
		name := func(i int) string { return fmt.Sprint("n", names[i]) }
		n := 1 + r.IntN(8)
		targets := r.Perm(10)
		at := map[string]int64{}
		var moves []moving
		for i := range n {
			at[name(i)] = int64(i + 1)
			if r.IntN(5) > 0 && targets[i] != i { // the others stay
				moves = append(moves, moveOf(int64(i+1), name(i), name(targets[i])))
			}
		}
		steps, blocked := order(slices.Clone(moves), maps.Clone(at))
		where := map[int64]string{}
		for p, id := range at {
			where[id] = p
		}
		for _, s := range steps {
			id, to := s.file.mine.ID, s.file.in.Path
			from, holder := where[id], at[to]
			switch {
			case s.with == nil && holder != 0:
				t.Fatalf("seed %d: %d goes over %d", seed, id, holder)
			case s.with == nil:
				delete(at, from)
			case s.with.mine.ID != holder:
				t.Fatalf("seed %d: %d swaps with %d, but %d is there", seed, id, s.with.mine.ID, holder)
			default:
				circles++
				at[from], where[holder] = holder, from
			}
			at[to], where[id] = id, to
		}
		stuck := map[int64]bool{}
		for _, m := range blocked {
			stuck[m.mine.ID] = true
		}
		for _, m := range moves {
			if !stuck[m.mine.ID] && where[m.mine.ID] != m.in.Path {
				t.Fatalf("seed %d: %d is at %s, want %s", seed, m.mine.ID, where[m.mine.ID], m.in.Path)
			}
			if stuck[m.mine.ID] && at[m.in.Path] == 0 {
				t.Fatalf("seed %d: %d is blocked, but %s is free", seed, m.mine.ID, m.in.Path)
			}
		}
	}
	if circles < 500 {
		t.Errorf("only %d swaps", circles)
	}
}
