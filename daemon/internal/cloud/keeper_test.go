package cloud

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"daemon/internal/chunks"
)

// fakeCloud makes any library, except those that are stuck.
type fakeCloud struct {
	mu    sync.Mutex
	made  []string // ids, once for each request
	fails int      // how many requests get a 503 first
	lose  int      // how many replies to POST get lost, after it's made
	stuck map[string]int
}

func (f *fakeCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails > 0 {
		f.fails--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		if code := f.stuck[body["id"]]; code != 0 {
			w.WriteHeader(code)
			return
		}
		f.made = append(f.made, body["id"])
		if f.lose > 0 {
			f.lose--
			panic(http.ErrAbortHandler)
		}
		w.Write([]byte(`{}`))
		return
	}
	id := strings.Split(r.URL.Path, "/")[2]
	if code := f.stuck[id]; code != 0 {
		w.WriteHeader(code)
		return
	}
	json.NewEncoder(w).Encode(map[string][]byte{"key": keyOf(id)})
}

func (f *fakeCloud) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.made)
}

func keyOf(id string) []byte { return bytes.Repeat([]byte(id[:1]), 32) }

type running struct {
	*Keeper
	wanted chan []Wanted
	mu     sync.Mutex
	made   []string
}

func (r *running) madeSoFar() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.made)
}

func runKeeper(t *testing.T, cloud *fakeCloud) *running {
	t.Helper()
	r := &running{Keeper: NewKeeper(newClient(t, cloud.ServeHTTP)), wanted: make(chan []Wanted)}
	r.firstRetry = 5 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(t.Context(), r.wanted, func(id string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.made = append(r.made, id)
			return nil
		})
	}()
	t.Cleanup(func() {
		close(r.wanted)
		<-done
	})
	return r
}

func (r *running) waitFor(t *testing.T, id string) {
	t.Helper()
	want, err := chunks.DeriveKeys(keyOf(id))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if got, ok := r.Keys(id); ok {
			if got != want {
				t.Fatalf("library %s has another key", id)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("library %s never got its key", id)
		}
	}
}

func want(id string, onServer bool) Wanted {
	return Wanted{User: "ada", Library: Library{ID: id, Name: "Folder " + id}, OnServer: onServer}
}

func TestMakesOnce(t *testing.T) {
	cloud := &fakeCloud{lose: 1}
	r := runKeeper(t, cloud)
	r.wanted <- []Wanted{want("a", false)}
	r.waitFor(t, "a")
	if got := cloud.requests(); !slices.Equal(got, []string{"a", "a"}) {
		t.Errorf("asked for %q, want the same one again", got)
	}
	if got := r.madeSoFar(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("told of %q", got)
	}
	// What was made doesn't start it again.
	r.wanted <- []Wanted{want("a", true)}
	r.wanted <- []Wanted{want("a", true)}
	if _, ok := r.Keys("a"); !ok || len(cloud.requests()) != 2 {
		t.Errorf("it started again")
	}
}

func TestAlreadyOnServer(t *testing.T) {
	cloud := &fakeCloud{}
	r := runKeeper(t, cloud)
	r.wanted <- []Wanted{want("a", true)}
	r.waitFor(t, "a")
	if len(cloud.requests()) != 0 || len(r.madeSoFar()) != 0 {
		t.Error("it was made again")
	}
}

func TestServerComesBack(t *testing.T) {
	r := runKeeper(t, &fakeCloud{fails: 3})
	r.wanted <- []Wanted{want("a", false)}
	r.waitFor(t, "a")
}

func TestOneStuck(t *testing.T) {
	r := runKeeper(t, &fakeCloud{stuck: map[string]int{"a": http.StatusNotFound}})
	r.wanted <- []Wanted{want("a", true), want("b", false), want("c", true)}
	r.waitFor(t, "b")
	r.waitFor(t, "c")
	if _, ok := r.Keys("a"); ok {
		t.Error("the stuck one has a key")
	}
}

func TestForgetsKeys(t *testing.T) {
	r := runKeeper(t, &fakeCloud{})
	r.wanted <- []Wanted{want("a", true), want("b", true)}
	r.waitFor(t, "a")
	r.waitFor(t, "b")
	r.wanted <- []Wanted{want("b", true)}
	r.wanted <- []Wanted{want("b", true)} // the one before is done now
	if _, ok := r.Keys("a"); ok {
		t.Error("the key is still there")
	}
	if _, ok := r.Keys("b"); !ok {
		t.Error("the other key is gone")
	}
}

func TestSomebodyElse(t *testing.T) {
	cloud := &fakeCloud{stuck: map[string]int{"a": http.StatusConflict}}
	r := runKeeper(t, cloud)
	r.wanted <- []Wanted{want("a", false), want("b", false)}
	r.waitFor(t, "b")
	time.Sleep(50 * time.Millisecond) // some retries
	if got := r.madeSoFar(); !slices.Equal(got, []string{"b"}) {
		t.Errorf("told of %q", got)
	}
	if _, ok := r.Keys("a"); ok {
		t.Error("it has a key")
	}
}
