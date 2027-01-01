package cloud

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"daemon/internal/syncengine"
)

func TestHistoryCalls(t *testing.T) {
	var got, reply string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + string(body))
		io.WriteString(w, reply)
	})
	expect := func(what string, ok bool, err error) {
		t.Helper()
		if !ok || err != nil || got != what {
			t.Errorf("%s: asked %s, and got %t, %v", what, got, ok, err)
		}
	}
	at := time.Date(2026, 12, 1, 10, 4, 0, 0, time.UTC)

	reply = `{"file_id": "f", "path": "a", "versions": [
		{"id": "w", "number": 2, "size": 5, "content_id": "AA==", "created_at": "2026-12-01T10:04:00Z", "device": "iMac", "newest": true,
			"branch": "00000000-0000-0000-0000-000000000000", "parent_id": "v", "merged_id": "u"},
		{"id": "v", "number": 1, "size": 4, "created_at": "2026-12-01T10:04:00Z", "device": "Mini", "title": "First", "tag": "sent", "branch": "b",
			"parent_id": "00000000-0000-0000-0000-000000000000", "merged_id": "00000000-0000-0000-0000-000000000000"}]}`
	versions, err := c.History(t.Context(), "f/x", 0)
	expect("GET /files/f%2Fx/versions?before=0", slices.Equal(versions, []syncengine.FileVersion{
		{ID: "w", Number: 2, Size: 5, CreatedAt: at, Device: "iMac", Newest: true, Parent: "v", Merged: "u"},
		{ID: "v", Number: 1, Size: 4, CreatedAt: at, Device: "Mini", Title: "First", Tag: "sent", Branch: "b"}}), err)
	_, err = c.History(t.Context(), "f", 3)
	expect("GET /files/f/versions?before=3", true, err)

	reply = `{"files": [{"id": "f", "version_id": "v", "path": "d/a", "size": 5, "device": "iMac", "deleted_at": "2026-12-01T10:04:00Z",
		"gone_at": "2026-12-31T10:04:00Z", "change": 8}]}`
	files, err := c.DeletedFiles(t.Context(), "7", 9)
	expect("GET /libraries/7/deleted?before=9", slices.Equal(files, []syncengine.DeletedFile{
		{ID: "f", Path: "d/a", Size: 5, DeletedAt: at, GoneAt: at.AddDate(0, 0, 30), Change: 8}}), err)

	reply = `{"result": "committed", "file_id": "f", "version_id": "w", "number": 3, "change": 9, "branch": "00000000-0000-0000-0000-000000000000"}`
	outcome, err := c.Restore(t.Context(), "f", "v")
	want := syncengine.Outcome{Result: "committed", FileID: "f", VersionID: "w", Number: 3, Change: 9}
	expect(`POST /files/f/restore {"version_id":"v"}`, outcome == want, err)
	outcome, err = c.Restore(t.Context(), "f", "")
	expect(`POST /files/f/restore {}`, outcome == want, err)
	reply = `{"result": "name_taken"}`
	outcome, err = c.Restore(t.Context(), "f", "")
	expect(`POST /files/f/restore {}`, outcome.Result == "name_taken", err)
}

func TestHistoryIsChecked(t *testing.T) {
	var reply string
	c := newClient(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, reply) })
	check := func(what string, ok bool, err error) {
		t.Helper()
		if (err == nil) != ok || !ok && !errors.Is(err, syncengine.ErrInvalid) {
			t.Errorf("%s: got %v", what, err)
		}
	}
	version := func(id string, number int, more string) string {
		return fmt.Sprintf(`{"id": %q, "number": %d%s}`, id, number, more)
	}
	for list, ok := range map[string]bool{
		"":                     true,
		version("v", 9, ""):    true,
		version("v", 10, ""):   false, // it was asked for those below that
		version("v", 0, ""):    false,
		version("../v", 9, ""): false,
		version("v", 9, "") + "," + version("w", 9, ""): false,
		version("v", 9, "") + "," + version("w", 8, ""): true,
		version("v", 9, `, "size": -1`):                 false,
		version("v", 9, `, "device": "a\u001b[2J"`):     false,
		version("v", 9, `, "title": "a\u0007"`):         false,
		version("v", 9, `, "tag": "a\n"`):               false,
		version("v", 9, `, "branch": "../b"`):           false,
		version("v", 9, `, "parent_id": "../b"`):        false,
		version("v", 9, `, "merged_id": "../b"`):        false,
	} {
		reply = `{"versions": [` + list + `]}`
		_, err := c.History(t.Context(), "f", 10)
		check(list, ok, err)
	}
	file := func(id, path string, size, change int64) string {
		return fmt.Sprintf(`{"id": %q, "path": %q, "size": %d, "change": %d}`, id, path, size, change)
	}
	for list, ok := range map[string]bool{
		"":                      true,
		file("f", "a", 1, 9):    true,
		file("f", "a", 1, 10):   false,
		file("f", "a", 1, 0):    false,
		file("f", "a", -1, 9):   false,
		file("f", "", 1, 9):     false,
		file("../f", "a", 1, 9): false,
		file("f", "a", 1, 9) + "," + file("g", "b", 1, 9): false,
		file("f", "a", 1, 9) + "," + file("g", "b", 1, 8): true,
	} {
		reply = `{"files": [` + list + `]}`
		_, err := c.DeletedFiles(t.Context(), "7", 10)
		check(list, ok, err)
	}
	reply = `{"result": "committed", "file_id": "../f", "version_id": "v"}`
	_, err := c.Restore(t.Context(), "f", "")
	check(reply, false, err)
}

func TestLabelAndStorage(t *testing.T) {
	var got, reply string
	code := http.StatusNoContent
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + string(body))
		w.WriteHeader(code)
		io.WriteString(w, reply)
	})
	title, none := "Final", ""
	if err := c.Label(t.Context(), "v/x", &title, nil); err != nil || got != `PATCH /versions/v%2Fx {"title":"Final"}` {
		t.Errorf("asked %s, and got %v", got, err)
	}
	if err := c.Label(t.Context(), "v", nil, &none); err != nil || got != `PATCH /versions/v {"tag":""}` {
		t.Errorf("asked %s, and got %v", got, err)
	}
	code = http.StatusBadRequest
	if err := c.Label(t.Context(), "v", &title, nil); !errors.Is(err, syncengine.ErrInvalid) {
		t.Errorf("got %v", err)
	}
	code, reply = http.StatusOK, `{"used_bytes": 60500000000, "limit_bytes": 100000000000}`
	if used, limit, err := c.Storage(t.Context()); err != nil || used != 60_500_000_000 || limit != 100_000_000_000 || got != "GET /me/storage" {
		t.Errorf("asked %s, and got %d, %d, %v", got, used, limit, err)
	}
	for _, reply = range []string{`{}`, `{"used_bytes": -1, "limit_bytes": 5}`, `no`} {
		if _, _, err := c.Storage(t.Context()); err == nil {
			t.Errorf("%s was accepted", reply)
		}
	}
}

func TestStorageFull(t *testing.T) {
	reply := ""
	c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInsufficientStorage)
		io.WriteString(w, reply)
	})
	for body, want := range map[string]string{`{"error": "secret", "missing_bytes": 1234}`: "1234 bytes", `secret`: "0 bytes", "": "0 bytes"} {
		reply = body
		_, err := c.StartUpload(t.Context(), "7", syncengine.Upload{ID: "u"})
		if !errors.Is(err, syncengine.ErrStorageFull) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: got %v", body, err)
		}
	}
}
