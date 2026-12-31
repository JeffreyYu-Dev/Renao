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

// A file that's saved just after another one is looked at too early. That isn't its fault, so it
// doesn't wait longer.
func TestBusyBecauseOfOthers(t *testing.T) {
	q := newTestQueue()
	q.add("a", at(0))
	q.add("saved", at(0.5))
	expectTake(t, q, at(2), "a", "saved")
	q.finish([]string{"saved"}, at(3)) // looking took a while
	expectNext(t, q, at(5))
	expectTake(t, q, at(5), "saved")
	q.finish([]string{"saved"}, at(5))
	expectNext(t, q, at(9))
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

// When a lot changes at once, only the folders of the files are remembered.
func TestManyFilesAreTheirFolders(t *testing.T) {
	q := newTestQueue()
	q.addFile("log", at(-10))
	expectTake(t, q, at(-8), "log")
	q.finish([]string{"log"}, at(-8)) // due at -4
	q.add("new", at(0))               // a folder, so everything in it has to be looked at
	for i := range 10 * maxFiles {
		q.addFile(fmt.Sprintf("new/%d/%d", i%3, i), at(0))
	}
	q.addFile("top", at(0))
	expectTake(t, q, at(2), "/", "new", "new/0/", "new/1/", "new/2/")

	// Until there are few again.
	q.finish(nil, at(2))
	q.addFile("new/0/1", at(3))
	expectTake(t, q, at(5), "new/0/1")
}

func TestManyBusyFilesAreTheirFolders(t *testing.T) {
	q := newTestQueue()
	q.add("d", at(0))
	expectTake(t, q, at(2), "d")
	var many []string
	for i := range 2 * maxFiles {
		many = append(many, fmt.Sprintf("d/%d/%d", i%2, i))
	}
	q.finish(many, at(2))
	if n := len(q.busy); n > 2 {
		t.Errorf("%d paths wait, want only their 2 folders", n)
	}
	expectTake(t, q, at(3.9))
	expectTake(t, q, at(4), "d/0/", "d/1/")
	q.finish([]string{"d/0/2", "d/1/"}, at(4))
	expectNext(t, q, at(6))
	expectTake(t, q, at(6), "d/0/2")
	if q.tired("d/0/2", at(301)) || !q.tired("d/0/2", at(302)) { // since the first look, at 2
		t.Error("a file forgets how long its folder has been busy")
	}
}

// A file in a folder that waits long because of others doesn't have to.
func TestAddToBusyFolder(t *testing.T) {
	q := newTestQueue()
	for i := range maxFiles + 1 {
		q.addFile(fmt.Sprint("d/", i), at(0))
	}
	for _, seconds := range []float64{2, 6, 14} {
		expectTake(t, q, at(seconds), "d/")
		q.finish([]string{"d/"}, at(seconds))
	}
	expectNext(t, q, at(30))
	q.addFile("d/new", at(15))
	expectNext(t, q, at(17))
	expectTake(t, q, at(17), "d/new")
	if q.tired("d/log", at(17)) {
		t.Error("nothing is tired yet")
	}
	q.finish([]string{"d/"}, at(17)) // the others are still busy, and wait as before
	expectNext(t, q, at(30))
	expectTake(t, q, at(30), "d/")
	if !q.tired("d/log", at(300)) {
		t.Error("it forgets when the folder got busy")
	}
}

// Somebody makes a folder in the place of a busy file.
func TestBusyFileIsNowAFolder(t *testing.T) {
	q := newTestQueue()
	q.addFile("a", at(0))
	expectTake(t, q, at(2), "a")
	q.finish([]string{"a"}, at(2))
	q.add("a", at(3))
	for i := range maxFiles + 1 {
		q.addFile(fmt.Sprint("d/", i), at(3))
	}
	expectTake(t, q, at(6), "a", "d/")
}

// Looking at a folder because of another file mustn't make a busy one wait anew.
func TestNeighboursOfABusyFile(t *testing.T) {
	q := newTestQueue()
	q.addFile("log", at(0))
	expectTake(t, q, at(2), "log")
	q.finish([]string{"log"}, at(2)) // due at 6
	q.addFile("other", at(3))
	expectTake(t, q, at(5), "other")
	q.finish([]string{"log"}, at(5)) // it's in the same folder, so it was found busy again
	expectNext(t, q, at(6))
	expectTake(t, q, at(6), "log")
	if !q.tired("log", at(300)) {
		t.Error("it forgets the first time")
	}
}

func TestTooManyFolders(t *testing.T) {
	q := newTestQueue()
	var many []string
	for i := range maxPaths + 1 {
		many = append(many, fmt.Sprintf("%d/x", i))
	}
	for _, p := range many {
		q.addFile(p, at(0))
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

// A file that has waited for the longest time still doesn't keep the daemon busy.
func TestAlwaysRests(t *testing.T) {
	q := newTestQueue()
	q.addFile("log", at(0))
	for range 40 {
		next, ok := q.next()
		if !ok {
			t.Fatal("it's forgotten")
		}
		expectTake(t, q, next, "log")
		q.finish([]string{"log"}, next)
		if after, _ := q.next(); after.Before(next.Add(2 * time.Second)) {
			t.Fatalf("after %v, it looks again in %v", next.Sub(start), after.Sub(next))
		}
	}
}
