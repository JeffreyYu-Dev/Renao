package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"uuid"

	"server/internal/files"
)

// listener reads the lines of GET /events.
type listener struct {
	lines chan string // closed when the server ends it
}

func (ts *testServer) listen(t *testing.T, p person, libraries ...string) *listener {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/events?library="+strings.Join(libraries, "&library="), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got %d", resp.StatusCode)
	}
	l := &listener{lines: make(chan string, 1000)}
	go func() {
		defer close(l.lines)
		for lines := bufio.NewScanner(resp.Body); lines.Scan(); {
			l.lines <- lines.Text()
		}
	}()
	return l
}

// until waits for a line, and returns how many signs of life came before it.
func (l *listener) until(t *testing.T, want files.News) (alive int) {
	t.Helper()
	late := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-l.lines:
			var got files.News
			switch {
			case !ok:
				t.Fatal("it ended")
			case line == "":
				alive++
				continue
			case json.Unmarshal([]byte(line), &got) != nil:
				t.Fatalf("got %q", line)
			}
			if got == want {
				return alive
			}
		case <-late:
			t.Fatalf("no %+v", want)
		}
	}
}

func (l *listener) ends(t *testing.T, within time.Duration) {
	t.Helper()
	late := time.After(within)
	for {
		select {
		case _, ok := <-l.lines:
			if !ok {
				return
			}
		case <-late:
			t.Fatal("it doesn't end")
		}
	}
}

func (ts *testServer) startListening(t *testing.T) (stop func()) {
	ctx, stop := context.WithCancel(t.Context())
	go ts.service.Listen(ctx)
	return stop
}

func TestEvents(t *testing.T) {
	ts := newTestServer(t, func(config *http.Server) {
		config.ReadTimeout, config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	})
	ts.startListening(t)
	ada, bo := ts.signInAs(t, "ada@example.com"), ts.signInAs(t, "bo@example.com")
	library, others := ts.newLibrary(t, ada), ts.newLibrary(t, bo)
	news := func(change int64) files.News { return files.News{Library: uuid.MustParse(library), Change: change} }
	l := ts.listen(t, ada, library, others)
	l.until(t, news(0))
	time.Sleep(600 * time.Millisecond) // longer than other answers may take
	if _, err := ts.db.Exec(t.Context(), `
		WITH changed AS (UPDATE libraries SET last_change = 1 RETURNING id)
		SELECT pg_notify('library_changes', id || ' 1') FROM changed`); err != nil {
		t.Fatal(err)
	}
	if alive := l.until(t, news(1)); alive < 3 {
		t.Errorf("only %d signs of life", alive)
	}
	select {
	case line := <-l.lines:
		if strings.Contains(line, others) {
			t.Error("Ada hears of Bo's library")
		}
	case <-time.After(time.Second):
		t.Error("no more signs of life")
	}
	ts.want(t, http.DefaultClient, request{method: "POST", path: "/auth/logout-all", bearer: ada.token}, http.StatusNoContent)
	l.ends(t, time.Second)

	thousand := strings.Repeat("&library="+library, 1001)
	for path, want := range map[string]int{
		"/events":                http.StatusBadRequest,
		"/events?library=nope":   http.StatusBadRequest,
		"/events?a=b" + thousand: http.StatusBadRequest,
	} {
		ts.want(t, http.DefaultClient, request{method: "GET", path: path, bearer: bo.token}, want)
	}
	ts.want(t, http.DefaultClient, request{method: "GET", path: "/events?library=" + library}, http.StatusUnauthorized)
}

func TestStopWhileListening(t *testing.T) {
	ts := newTestServer(t)
	stop := ts.startListening(t)
	ada := ts.signInAs(t, "ada@example.com")
	l := ts.listen(t, ada, ts.newLibrary(t, ada))
	<-l.lines
	stop()
	// The client may have opened one more than it needed, and the server waits for that.
	http.DefaultClient.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := ts.Config.Shutdown(ctx); err != nil {
		t.Error(err)
	}
	l.ends(t, time.Second)
}
