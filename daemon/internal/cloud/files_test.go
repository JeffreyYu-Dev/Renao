package cloud

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"daemon/internal/chunks"
	"daemon/internal/syncengine"
)

func TestFileCalls(t *testing.T) {
	var got, body, reply string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r.Method+" "+r.URL.EscapedPath(), string(b)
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
	ctx := t.Context()
	name := chunks.Name{0: 1, 31: 2}
	const text = "AQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAI="

	reply = `{"missing": [1]}`
	missing, err := c.StartUpload(ctx, "7", syncengine.Upload{ID: "u", Chunks: []chunks.Chunk{{Name: name, Size: 5}}, Files: []syncengine.NewVersion{
		{Path: "a/b", Size: 5, ContentID: name, ModifiedNS: 9, Executable: true, Chunks: []int{0}},
		{FileID: "f", BasedOn: "v", ContentID: name},
		{FileID: "g", ContentID: name, Side: true},
	}})
	expect("POST /libraries/7/uploads", `{"id":"u","chunks":[{"name":"`+text+`","size":5}],"files":[`+
		`{"path":"a/b","size":5,"content_id":"`+text+`","modified_ns":9,"executable":true,"chunks":[0]},`+
		`{"file_id":"f","based_on":"v","size":0,"content_id":"`+text+`","modified_ns":0,"executable":false,"chunks":[]},`+
		`{"file_id":"g","size":0,"content_id":"`+text+`","modified_ns":0,"executable":false,"chunks":[],"side":true}]}`, missing, []int{1}, err)

	missing, err = c.Missing(ctx, "u")
	expect("GET /uploads/u", "", missing, []int{1}, err)

	missing, err = c.Stored(ctx, "u", []int{1, 2})
	expect("POST /uploads/u/stored", `{"chunks":[1,2]}`, missing, []int{1}, err)

	reply = `{"links": [{"url": "https://bucket/x", "headers": {"A": "b"}}]}`
	links, err := c.Links(ctx, "u", []syncengine.Sealed{{Chunk: 1, Size: 47, SHA256: name}})
	expect("POST /uploads/u/links", `{"chunks":[{"chunk":1,"size":47,"sha256":"`+text+`"}]}`,
		links, []syncengine.Link{{URL: "https://bucket/x", Headers: map[string]string{"A": "b"}}}, err)
	if _, err := c.Links(ctx, "u", make([]syncengine.Sealed, 2)); err == nil {
		t.Error("one link for two chunks was accepted")
	}

	// The server writes no id as zeros.
	const none = "00000000-0000-0000-0000-000000000000"
	outcomes := []syncengine.Outcome{
		{Result: "committed", FileID: "f", VersionID: "v", Number: 3, Change: 9},
		{Result: "branched", FileID: "g", VersionID: "w", Number: 4, Change: 8, Branch: "b"},
		{Result: "name_taken", FileID: "h", Change: 7},
		{Result: "outdated"},
	}
	answers := `[{"result": "committed", "file_id": "f", "version_id": "v", "number": 3, "change": 9, "branch": "` + none + `"},
		{"result": "branched", "file_id": "g", "version_id": "w", "number": 4, "change": 8, "branch": "b"},
		{"result": "name_taken", "file_id": "h", "version_id": "` + none + `", "change": 7, "branch": "` + none + `"},
		{"result": "outdated", "file_id": "` + none + `", "version_id": "` + none + `", "number": 0, "change": 0, "branch": "` + none + `"}]`
	reply = `{"missing": null, "files": ` + answers + `}`
	files, missing, err := c.FinishUpload(ctx, "u")
	expect("POST /uploads/u/finish", "", files, outcomes, err)
	if len(missing) != 0 {
		t.Errorf("missing %v", missing)
	}
	// As a server from before side branches says it.
	reply = `{"files": [{"result": "committed", "file_id": "f", "version_id": "v", "number": 3, "change": 9}]}`
	files, _, err = c.FinishUpload(ctx, "u")
	expect("POST /uploads/u/finish", "", files, outcomes[:1], err)

	reply = `{"results": ` + answers + `}`
	results, err := c.SendChanges(ctx, "7", []syncengine.FileChange{{FileID: "f", BasedOn: "v", Path: "x"},
		{FileID: "g", BasedOn: "w", Deleted: true, Branch: "b"}, {FileID: "h", BasedOn: "v", Path: "y"}, {FileID: "i", BasedOn: "v", Deleted: true}})
	expect("POST /libraries/7/changes", `{"changes":[{"file_id":"f","based_on":"v","path":"x","deleted":false},`+
		`{"file_id":"g","based_on":"w","path":"","deleted":true,"branch":"b"},{"file_id":"h","based_on":"v","path":"y","deleted":false},`+
		`{"file_id":"i","based_on":"v","path":"","deleted":true}]}`, results, outcomes, err)
	if _, err := c.SendChanges(ctx, "7", make([]syncengine.FileChange, 2)); err == nil {
		t.Error("four answers for two changes were accepted")
	}

	settled, err := c.Settle(ctx, "7", []syncengine.Settling{{FileID: "f", Keep: "v", Seen: []string{"v", "w"}}, {FileID: "g", Separate: true, Seen: []string{"x", "y"}},
		{FileID: "h", Keep: "z", Seen: []string{"z"}}, {FileID: "i", Keep: "z", Seen: []string{"z"}}})
	expect("POST /libraries/7/settle", `{"files":[{"file_id":"f","keep":"v","separate":false,"seen":["v","w"]},`+
		`{"file_id":"g","separate":true,"seen":["x","y"]},{"file_id":"h","keep":"z","separate":false,"seen":["z"]},`+
		`{"file_id":"i","keep":"z","separate":false,"seen":["z"]}]}`, settled, outcomes, err)
	if _, err := c.Settle(ctx, "7", make([]syncengine.Settling, 2)); !errors.Is(err, syncengine.ErrInvalid) {
		t.Errorf("four answers for two files: got %v", err)
	}
}

func TestFileErrors(t *testing.T) {
	status := 0
	c := newClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	for code, want := range map[int]error{404: syncengine.ErrNotThere, 400: syncengine.ErrInvalid, 413: syncengine.ErrInvalid, 507: syncengine.ErrStorageFull, 500: nil, 503: nil} {
		status = code
		_, err := c.Missing(t.Context(), "u")
		for _, known := range []error{syncengine.ErrNotThere, syncengine.ErrInvalid, syncengine.ErrStorageFull, ErrNotFound} {
			should := known == want || known == ErrNotFound && want == syncengine.ErrNotThere
			if err == nil || errors.Is(err, known) != should {
				t.Errorf("%d: got %v", code, err)
			}
		}
	}
}

// linkTo returns a link to a bucket that answers like this.
func linkTo(t *testing.T, bucket http.HandlerFunc) syncengine.Link {
	t.Helper()
	c := newClient(t, bucket)
	return syncengine.Link{URL: c.server.String() + "/chunk?X-Amz-Signature=secret", Headers: map[string]string{"If-None-Match": "*"}}
}

func TestSend(t *testing.T) {
	c := newClient(t, nil)
	sealed := []byte("a sealed chunk")
	for status, want := range map[int]error{
		200: nil, 412: nil, 403: syncengine.ErrLinkEnded, 400: syncengine.ErrRefused, 411: syncengine.ErrRefused, 307: syncengine.ErrRefused,
	} {
		calls := 0
		link := linkTo(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			body, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPut || !bytes.Equal(body, sealed) || r.ContentLength != int64(len(sealed)) {
				t.Errorf("got %s with %q", r.Method, body)
			}
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("Authorization") != "" {
				t.Errorf("the headers are %v", r.Header)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(status)
		})
		if err := c.Send(t.Context(), link, sealed); !errors.Is(err, want) || calls != 1 {
			t.Errorf("%d: got %v after %d calls", status, err, calls)
		}
	}
	for _, status := range []int{500, 503, 429, 408} {
		link := linkTo(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		err := c.Send(t.Context(), link, sealed)
		if err == nil || errors.Is(err, syncengine.ErrRefused) || errors.Is(err, syncengine.ErrLinkEnded) {
			t.Errorf("%d: got %v", status, err)
		}
	}
}

func TestSendErrorsHaveNoLink(t *testing.T) {
	c := newClient(t, nil)
	links := map[string]syncengine.Link{
		"broken":  {URL: "http://bucket\x7f/?X-Amz-Signature=secret"},
		"refused": {URL: "http://127.0.0.1:1/?X-Amz-Signature=secret"},
		"cut off": linkTo(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }),
		"late": linkTo(t, func(_ http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}),
	}
	for _, status := range []int{307, 400, 403, 500} {
		links[http.StatusText(status)] = linkTo(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", r.URL.String())
			w.WriteHeader(status)
			io.WriteString(w, "X-Amz-Signature=secret")
		})
	}
	for what, link := range links {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		err := c.Send(ctx, link, []byte("x"))
		cancel()
		if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "X-Amz") {
			t.Errorf("%s: got %v", what, err)
		}
	}
}

func TestSpeedLimit(t *testing.T) {
	c := newClient(t, nil)
	link := linkTo(t, func(_ http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) })
	send := func(size int) time.Duration {
		t.Helper()
		began := time.Now()
		if err := c.Send(t.Context(), link, make([]byte, size)); err != nil {
			t.Fatal(err)
		}
		return time.Since(began)
	}
	c.LimitUploads(2 << 20)
	if took := send(1 << 20); took < 300*time.Millisecond || took > 3*time.Second {
		t.Errorf("1 MB at 2 MB a second took %v", took)
	}
	// Somebody changes it in the middle of a chunk that would take 16 seconds.
	c.LimitUploads(64 << 10)
	time.AfterFunc(50*time.Millisecond, func() { c.LimitUploads(0) })
	if took := send(1 << 20); took > 5*time.Second {
		t.Errorf("1 MB took %v after the limit was gone", took)
	}
}

func TestWaitForKeys(t *testing.T) {
	r := runKeeper(t, &fakeCloud{fails: 2})
	got := make(chan chunks.Keys, 1)
	go func() {
		keys, err := r.WaitForKeys(t.Context(), "a")
		if err != nil {
			t.Error(err)
		}
		got <- keys
	}()
	r.wanted <- []Wanted{want("a", false)}
	right, err := chunks.DeriveKeys(keyOf("a"))
	if err != nil {
		t.Fatal(err)
	}
	if keys := <-got; keys != right {
		t.Error("these are other keys")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := r.WaitForKeys(ctx, "b"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}
