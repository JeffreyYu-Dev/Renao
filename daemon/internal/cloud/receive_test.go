package cloud

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"daemon/internal/chunks"
	"daemon/internal/syncengine"
)

func TestReceive(t *testing.T) {
	var got, body, reply string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r.Method+" "+r.URL.RequestURI(), string(b)
		if r.Header.Get("Authorization") != "Bearer ada's token" {
			t.Errorf("%s has no token", got)
		}
		io.WriteString(w, reply)
	})
	expect := func(call, sent string, answer, want any, err error) {
		t.Helper()
		if err != nil || got != call || body != sent {
			t.Errorf("got %s with %s, %v\nwant %s with %s", got, body, err, call, sent)
		}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("%s: got %+v, want %+v", call, answer, want)
		}
	}
	name := chunks.Name{0: 1, 31: 2}
	const text = "AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAI="

	reply = `{"files": [{"id": "f", "version_id": "v", "path": "a/b", "size": 5, "content_id": "` + text + `", "modified_ns": 9, "executable": true,
		"deleted": false, "change": 42, "device": "iMac", "branches": [{"id": "b", "version_id": "x", "device": "MacBook Pro"}, {"id": "c", "version_id": "y", "device": ""}]},
		{"id": "g", "version_id": "w", "path": "", "size": 0, "content_id": "` + text + `", "deleted": true, "change": 43},
		{"id": "h", "version_id": "z", "path": "c", "size": 0, "content_id": "` + text + `", "change": 44, "device": "", "branches": []}]}`
	files, err := c.ChangesAfter(t.Context(), "7", 41)
	expect("GET /libraries/7/changes?after=41", "", files, []syncengine.Remote{
		{Change: 42, FileID: "f", VersionID: "v", Path: "a/b", Size: 5, ModifiedNS: 9, ContentID: name, Executable: true, Device: "iMac",
			Branches: []syncengine.Branch{{ID: "b", Version: "x", Device: "MacBook Pro"}, {ID: "c", Version: "y"}}},
		{Change: 43, FileID: "g", VersionID: "w", ContentID: name, Deleted: true},
		{Change: 44, FileID: "h", VersionID: "z", Path: "c", ContentID: name},
	}, err)

	reply = `{"versions": [[{"name": "` + text + `", "size": 5}], []]}`
	versions, err := c.Versions(t.Context(), "7", []string{"v", "w"})
	expect("POST /libraries/7/versions", `{"versions":["v","w"]}`, versions, [][]chunks.Chunk{{{Name: name, Size: 5}}, {}}, err)

	reply = `{"links": [{"url": "https://bucket/x", "headers": {"A": "b"}}]}`
	links, err := c.Downloads(t.Context(), "7", []chunks.Name{name})
	expect("POST /libraries/7/links", `{"chunks":["`+text+`"]}`, links,
		[]syncengine.Link{{URL: "https://bucket/x", Headers: map[string]string{"A": "b"}}}, err)
}

// A server that was taken over mustn't get the daemon to do anything odd.
func TestRepliesAreChecked(t *testing.T) {
	var reply string
	c := newClient(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, reply) })
	id := func(n int) string { return base64.StdEncoding.EncodeToString(make([]byte, n)) }
	file := func(id, version, content string, size, change int64) string {
		return fmt.Sprintf(`{"id": %q, "version_id": %q, "path": "a", "size": %d, "content_id": %q, "change": %d}`, id, version, size, content, change)
	}
	for list, ok := range map[string]bool{
		file("f", "v", id(32), 100<<30, 8):                                   true,
		file("f", "v", id(32), 100<<30+1, 8):                                 false,
		file("f", "v", id(32), -1, 8):                                        false,
		file("f", "v", id(31), 1, 8):                                         false,
		file("", "v", id(32), 1, 8):                                          false,
		file("f", "", id(32), 1, 8):                                          false,
		file("f", "a/v", id(32), 1, 8):                                       false,
		file("f", "../v", id(32), 1, 8):                                      false,
		file("f", "v", id(32), 1, 7):                                         false,
		file("f", "v", id(32), 1, 9) + "," + file("g", "v", id(32), 1, 9):    false,
		file("f", "v", id(32), 1, 9) + "," + file("g", "v", id(32), 1, 1000): true,
	} {
		reply = `{"files": [` + list + `]}`
		if _, err := c.ChangesAfter(t.Context(), "7", 7); (err == nil) != ok || !ok && !errors.Is(err, syncengine.ErrInvalid) {
			t.Errorf("%s: got %v", list, err)
		}
	}
	from := func(device, branches string) string {
		return strings.TrimSuffix(file("f", "v", id(32), 1, 8), "}") + fmt.Sprintf(`, "device": "%s", "branches": [%s]}`, device, branches)
	}
	for list, ok := range map[string]bool{
		from("iMac", ""): true,
		from(strings.Repeat("機", 100), `{"id": "b", "version_id": "w", "device": "`+strings.Repeat("機", 100)+`"}`): true,
		from(strings.Repeat("a", 101), ""): false,
		from(`a\u001b[2Jb`, ""):            false,
		from("", `{"id": "b", "version_id": "w", "device": "`+strings.Repeat("a", 101)+`"}`): false,
		from("", `{"id": "b", "version_id": "w", "device": "a\u0007"}`):                      false,
		from("", `{"id": "", "version_id": "w"}`):                                            false,
		from("", `{"id": "00000000-0000-0000-0000-000000000000", "version_id": "w"}`):        false,
		from("", `{"id": "b", "version_id": "../w"}`):                                        false,
		from("", `{"id": "b", "version_id": "w"}, {"id": "b", "version_id": "x"}`):           false,
		from("", `{"id": "b", "version_id": "w"}, {"id": "c", "version_id": "x"}`):           true,
	} {
		reply = `{"files": [` + list + `]}`
		if _, err := c.ChangesAfter(t.Context(), "7", 7); (err == nil) != ok || !ok && !errors.Is(err, syncengine.ErrInvalid) {
			t.Errorf("%s: got %v", list, err)
		}
	}
	for answer, ok := range map[string]bool{
		`{"result": "committed", "file_id": "f", "version_id": "v"}`:                 true,
		`{"result": "committed", "file_id": "f"}`:                                    false,
		`{"result": "committed", "version_id": "v"}`:                                 false,
		`{"result": "committed", "file_id": "../f", "version_id": "v"}`:              false,
		`{"result": "committed", "file_id": "f", "version_id": "a/v"}`:               false,
		`{"result": "branched", "file_id": "f", "version_id": "v", "branch": "b"}`:   true,
		`{"result": "branched", "file_id": "f", "version_id": "v"}`:                  false,
		`{"result": "branched", "file_id": "f", "version_id": "v", "branch": "b b"}`: false,
		`{"result": "name_taken"}`:                                                   true,
		`{"result": "name_taken", "file_id": "../f"}`:                                false,
		`{"result": "something new"}`:                                                true,
	} {
		reply = `{"files": [` + answer + `], "results": [` + answer + `]}`
		_, _, finish := c.FinishUpload(t.Context(), "u")
		_, change := c.SendChanges(t.Context(), "7", make([]syncengine.FileChange, 1))
		_, settle := c.Settle(t.Context(), "7", make([]syncengine.Settling, 1))
		for _, err := range []error{finish, change, settle} {
			if (err == nil) != ok || !ok && !errors.Is(err, syncengine.ErrInvalid) {
				t.Errorf("%s: got %v", answer, err)
			}
		}
	}
	for list, ok := range map[string]bool{
		`[{"name": "` + id(32) + `", "size": 8388608}]`: true,
		`[{"name": "` + id(32) + `", "size": 8388609}]`: false,
		`[{"name": "` + id(32) + `", "size": 0}]`:       false,
		`[{"name": "` + id(33) + `", "size": 1}]`:       false,
		`[], []`: false,
		``:       false,
	} {
		reply = `{"versions": [` + list + `]}`
		if _, err := c.Versions(t.Context(), "7", []string{"v"}); (err == nil) != ok || !ok && !errors.Is(err, syncengine.ErrInvalid) {
			t.Errorf("%s: got %v", list, err)
		}
	}
	reply = `{"links": [{"url": "x"}]}`
	if _, err := c.Downloads(t.Context(), "7", make([]chunks.Name, 2)); !errors.Is(err, syncengine.ErrInvalid) {
		t.Errorf("one link for two chunks: got %v", err)
	}
}

func TestFetch(t *testing.T) {
	c := newClient(t, nil)
	for status, want := range map[int]error{200: nil, 403: syncengine.ErrLinkEnded, 404: syncengine.ErrRefused, 400: syncengine.ErrRefused, 307: syncengine.ErrRefused} {
		calls := 0
		link := linkTo(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.Method != http.MethodGet || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Authorization") != "" {
				t.Errorf("got %s with %v", r.Method, r.Header)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
			io.WriteString(w, "sealed")
		})
		got, err := c.Fetch(t.Context(), link, 6)
		if !errors.Is(err, want) || (err == nil) != (want == nil) || calls != 1 || err == nil && string(got) != "sealed" {
			t.Errorf("%d: got %q, %v after %d calls", status, got, err, calls)
		}
		if _, err := c.Fetch(t.Context(), link, 5); status == 200 && !errors.Is(err, syncengine.ErrRefused) {
			t.Errorf("a byte too long: got %v", err)
		}
	}
	trouble := map[string]http.HandlerFunc{
		"cut off": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "6")
			io.WriteString(w, "sea")
		},
		"no answer": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"late":      func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	}
	for _, status := range []int{500, 503, 429, 408} {
		trouble[fmt.Sprint(status)] = func(w http.ResponseWriter, r *http.Request) { http.Error(w, r.URL.String(), status) }
	}
	links := map[string]syncengine.Link{
		"broken":  {URL: "http://bucket\x7f/?X-Amz-Signature=secret"},
		"refused": {URL: "http://127.0.0.1:1/?X-Amz-Signature=secret"},
	}
	for what, answer := range trouble {
		links[what] = linkTo(t, answer)
	}
	for what, link := range links {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		_, err := c.Fetch(ctx, link, 100)
		cancel()
		if err == nil || errors.Is(err, syncengine.ErrRefused) || errors.Is(err, syncengine.ErrLinkEnded) {
			t.Errorf("%s: got %v", what, err)
		} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "X-Amz") {
			t.Errorf("%s: the link is in %v", what, err)
		}
	}
}

func TestListen(t *testing.T) {
	const news = `{"library":"a","change":7}` + "\n"
	for what, test := range map[string]struct {
		needs string // the token
		send  []string
		pause time.Duration
		want  int // news
		calls int
	}{
		"news and signs of life": {"token 0", []string{news, "\n", "\n", news}, 60 * time.Millisecond, 2, 1},
		"silence":                {"token 0", []string{news, news}, time.Second, 1, 1},
		"no JSON":                {"token 0", []string{news, "news\n", news}, 0, 1, 1},
		"a number below 0":       {"token 0", []string{`{"library":"a","change":-1}` + "\n"}, 0, 0, 1},
		"a refused token":        {"token 1", []string{news}, 0, 1, 2},
		"signed out":             {"none", nil, 0, 0, 2},
		"an endless line":        {"token 0", []string{news, strings.Repeat("x", 100_000)}, 0, 1, 1},
	} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.RequestURI() != "/events?library=a&library=b" {
				t.Errorf("got %s", r.URL.RequestURI())
			}
			if r.Header.Get("Authorization") != "Bearer "+test.needs {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			for _, line := range test.send {
				io.WriteString(w, line)
				http.NewResponseController(w).Flush()
				select {
				case <-time.After(test.pause):
				case <-r.Context().Done():
					return
				}
			}
		}))
		address, _ := url.Parse(server.URL)
		c := New(address, &renewed{}, 0)
		c.silence = 150 * time.Millisecond
		got, began := 0, time.Now()
		err := c.Listen(t.Context(), []string{"a", "b"}, func(library string, change int64) {
			if got++; library != "a" || change != 7 {
				t.Errorf("%s: got %s at %d", what, library, change)
			}
		})
		if err == nil || got != test.want || calls != test.calls || time.Since(began) > 800*time.Millisecond {
			t.Errorf("%s: %d times news and %d calls in %v, then %v", what, got, calls, time.Since(began), err)
		}
		server.Close()
	}
}

func TestListenStops(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := c.Listen(ctx, []string{"a"}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}
