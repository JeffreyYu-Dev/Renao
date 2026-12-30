package syncengine

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

var start = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// at is a moment, in seconds after the start.
func at(seconds float64) time.Time { return start.Add(time.Duration(seconds * float64(time.Second))) }

func newTestQueue() *queue { return newQueue(2*time.Second, 5*time.Minute) }

func expectTake(t *testing.T, q *queue, now time.Time, want ...string) {
	t.Helper()
	got, all := q.take(now)
	slices.Sort(got)
	if all || !slices.Equal(got, want) {
		t.Errorf("at %v: got %q, everything %t, want %q", now.Sub(start), got, all, want)
	}
}

func expectNext(t *testing.T, q *queue, want time.Time) {
	t.Helper()
	if got, ok := q.next(); !ok || !got.Equal(want) {
		t.Errorf("next: got %v, %t, want %v", got.Sub(start), ok, want.Sub(start))
	}
}

func TestQueue(t *testing.T) {
	q := newTestQueue()
	if _, ok := q.next(); ok {
		t.Error("an empty queue has something next")
	}
	for i := range 19 { // events that never stop can't hold it up
		q.add("a", at(float64(i)/10))
		q.add("b", at(float64(i)/10))
	}
	select {
	case <-q.changed():
	default:
		t.Error("nobody was told")
	}
	expectNext(t, q, at(2))
	expectTake(t, q, at(1.9))
	expectTake(t, q, at(2), "a", "b")
	q.finish(nil, at(2))
	expectTake(t, q, at(100))
	if at, ok := q.next(); ok {
		t.Errorf("still something next, at %v", at)
	}
}

func TestBusyWaitsLonger(t *testing.T) {
	q := newTestQueue()
	q.add("log", at(0))
	for _, seconds := range []float64{2, 6, 14, 30, 62, 126, 254, 300} {
		expectNext(t, q, at(seconds))
		q.add("log", at(seconds-0.5)) // doesn't make it sooner
		expectNext(t, q, at(seconds))
		expectTake(t, q, at(seconds), "log")
		if tired := q.tired("log", at(seconds)); tired != (seconds == 300) {
			t.Errorf("after %v seconds: tired is %t", seconds, tired)
		}
		q.finish([]string{"log"}, at(seconds))
	}
}

func TestForgets(t *testing.T) {
	q := newTestQueue()
	q.add("a", at(0))
	expectTake(t, q, at(2), "a")
	q.finish([]string{"a"}, at(2))
	expectTake(t, q, at(6), "a")
	q.finish(nil, at(6))

	q.add("a", at(400))
	expectNext(t, q, at(402))
	expectTake(t, q, at(402), "a")
	if q.tired("a", at(402)) {
		t.Error("it remembers the first time")
	}
}

func TestAddWhileLooking(t *testing.T) {
	q := newTestQueue()
	q.add("a", at(0))
	expectTake(t, q, at(2), "a")
	q.add("a", at(3))
	q.finish(nil, at(4))
	expectTake(t, q, at(5), "a")
}

func TestAddAll(t *testing.T) {
	q := newTestQueue()
	q.add("a", at(0))
	q.addAll(at(1))
	expectNext(t, q, at(2))
	if paths, all := q.take(at(2)); !all || len(paths) > 0 {
		t.Errorf("got %q, %t, want everything", paths, all)
	}
	q.finish([]string{"new"}, at(3)) // one that was only found by looking at everything
	expectNext(t, q, at(5))
	expectTake(t, q, at(5), "new")
	q.finish([]string{"new"}, at(5))
	expectNext(t, q, at(9))
}

func TestTooMany(t *testing.T) {
	q := newTestQueue()
	var many []string
	for i := range maxPaths + 1 {
		many = append(many, fmt.Sprint(i))
	}
	for _, p := range many {
		q.add(p, at(0))
	}
	expectNext(t, q, at(2))
	if paths, all := q.take(at(2)); !all || len(paths) > 0 {
		t.Errorf("got %d paths, %t, want everything", len(paths), all)
	}
	q.finish(many, at(2))
	expectNext(t, q, at(12))
	if paths, all := q.take(at(12)); !all || len(paths) > 0 {
		t.Errorf("got %d paths, %t, want everything", len(paths), all)
	}
}

func TestBusyAndAddedWhileLooking(t *testing.T) {
	q := newTestQueue()
	q.add("log", at(0))
	for _, seconds := range []float64{2, 6, 14, 30, 62, 126, 254, 300} {
		expectTake(t, q, at(seconds), "log")
		if tired := q.tired("log", at(seconds)); tired != (seconds == 300) {
			t.Errorf("after %v seconds: tired is %t", seconds, tired)
		}
		q.add("log", at(seconds)) // it changes while it's being looked at
		q.finish([]string{"log"}, at(seconds))
	}
}
