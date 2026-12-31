package httpapi

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/files"
)

// upload sends a file whole, as a daemon does.
func (ts *testServer) upload(t *testing.T, p person, library string, u files.Upload) files.Outcome {
	t.Helper()
	path, sealed := "/uploads/"+u.ID.String(), bytes.Repeat([]byte("x"), 45)
	var left missing
	ts.call(t, post(p, "/libraries/"+library+"/uploads", u), &left)
	sum := sha256.Sum256(sealed)
	for _, chunk := range left.Missing {
		var links struct {
			Links []struct {
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"links"`
		}
		ts.call(t, post(p, path+"/links", map[string]any{"chunks": []files.Sealed{{Chunk: chunk, Size: 45, SHA256: sum[:]}}}), &links)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, links.Links[0].URL, bytes.NewReader(sealed))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range links.Links[0].Headers {
			req.Header.Set(name, value)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if len(left.Missing) > 0 {
		ts.call(t, post(p, path+"/stored", map[string]any{"chunks": left.Missing}), nil)
	}
	var finished files.Finished
	ts.call(t, post(p, path+"/finish", nil), &finished)
	if len(finished.Files) != 1 {
		t.Fatalf("got %+v", finished)
	}
	return finished.Files[0]
}

func TestHistoryRoutes(t *testing.T) {
	ts := newTestServer(t)
	ada, bo := ts.signInAs(t, "ada@example.com"), ts.signInAs(t, "bo@example.com")
	library := ts.newLibrary(t, ada)
	first := ts.upload(t, ada, library, one("Notes/a.txt", "one"))
	edit := one("", "two")
	edit.Files[0].FileID, edit.Files[0].BasedOn = first.FileID, first.VersionID
	second := ts.upload(t, ada, library, edit)
	file, version := "/files/"+first.FileID.String(), "/versions/"+first.VersionID.String()
	get := func(p person, path string) request { return request{method: "GET", path: path, bearer: p.token} }

	label := request{method: "PATCH", path: version, bearer: ada.token, body: map[string]string{"title": "Sent to Bo"}}
	ts.want(t, http.DefaultClient, label, http.StatusNoContent)
	var h files.History
	ts.call(t, get(ada, file+"/versions"), &h)
	if len(h.Versions) != 2 || h.Path != "Notes/a.txt" || !h.Versions[0].Newest || h.Versions[1].Title != "Sent to Bo" {
		t.Errorf("got %+v", h)
	}
	ts.call(t, get(ada, file+"/versions?before=2"), &h)
	if len(h.Versions) != 1 || h.Versions[0].Number != 1 {
		t.Errorf("before 2: got %+v", h)
	}

	ts.call(t, post(ada, "/libraries/"+library+"/changes", map[string]any{"changes": []files.Change{{FileID: first.FileID, BasedOn: second.VersionID, Deleted: true}}}), nil)
	var deleted struct {
		Files []files.DeletedFile `json:"files"`
	}
	ts.call(t, get(ada, "/libraries/"+library+"/deleted"), &deleted)
	if len(deleted.Files) != 1 || deleted.Files[0].ID != first.FileID {
		t.Errorf("got %+v", deleted)
	}
	var back files.Outcome
	ts.call(t, post(ada, file+"/restore", map[string]any{}), &back)
	if back.Result != files.Committed || back.VersionID != second.VersionID {
		t.Errorf("got %+v", back)
	}
	ts.call(t, post(ada, file+"/restore", map[string]any{"version_id": first.VersionID}), &back)
	if back.Number != 3 {
		t.Errorf("got %+v", back)
	}

	for _, test := range []struct {
		who    person
		status int
	}{{bo, http.StatusNotFound}, {person{}, http.StatusUnauthorized}} {
		label.bearer = test.who.token
		for _, r := range []request{label, get(test.who, file+"/versions"), get(test.who, "/libraries/"+library+"/deleted"), post(test.who, file+"/restore", map[string]any{})} {
			ts.want(t, http.DefaultClient, r, test.status)
		}
	}
	label.bearer, label.body = ada.token, map[string]string{}
	for _, r := range []request{label, get(ada, file+"/versions?before=x"), get(ada, "/libraries/"+library+"/deleted?before=-1"), post(ada, file+"/restore", "text")} {
		ts.want(t, http.DefaultClient, r, http.StatusBadRequest)
	}
	ts.want(t, http.DefaultClient, get(ada, "/files/"+uuid.New().String()+"/versions"), http.StatusNotFound)
}

func TestStorageFull(t *testing.T) {
	answer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(answer)
	failWith(c, fmt.Errorf("start an upload: %w", &files.StorageFullError{Missing: 42}))
	if got := answer.Body.String(); answer.Code != http.StatusInsufficientStorage || got != `{"error":"the storage is full","missing_bytes":42}` {
		t.Errorf("got %d, %s", answer.Code, got)
	}
}
