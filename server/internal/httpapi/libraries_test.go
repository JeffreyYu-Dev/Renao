package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/auth"
	"server/internal/libraries"
)

// person is somebody who is signed in.
type person struct {
	id, token string
}

func (ts *testServer) signInAs(t *testing.T, email string) person {
	t.Helper()
	ts.email = email
	token := ts.signInApp(t, "desktop", desktopRedirect, "Mac").AccessToken
	var user auth.User
	if status := ts.send(t, http.DefaultClient, request{method: "GET", path: "/me", bearer: token}, &user); status != http.StatusOK {
		t.Fatalf("/me: got %d", status)
	}
	return person{id: user.ID.String(), token: token}
}

func (p person) makes(id, name string) request {
	return request{method: "POST", path: "/libraries", bearer: p.token,
		body: map[string]string{"id": id, "user_id": p.id, "name": name}}
}

func (p person) list(t *testing.T, ts *testServer) []libraries.Library {
	t.Helper()
	var list struct {
		Libraries []libraries.Library `json:"libraries"`
	}
	if status := ts.send(t, http.DefaultClient, request{method: "GET", path: "/libraries", bearer: p.token}, &list); status != http.StatusOK {
		t.Errorf("list: got %d", status)
	}
	if list.Libraries == nil {
		t.Error("the list is null")
	}
	return list.Libraries
}

func (p person) key(t *testing.T, ts *testServer, id string) []byte {
	t.Helper()
	var body struct {
		Key []byte `json:"key"`
	}
	if status := ts.send(t, http.DefaultClient, request{method: "GET", path: "/libraries/" + id + "/key", bearer: p.token}, &body); status != http.StatusOK {
		t.Errorf("key: got %d", status)
	}
	return body.Key
}

func TestLibraries(t *testing.T) {
	ts := newTestServer(t)
	ada := ts.signInAs(t, "ada@example.com")
	if got := ada.list(t, ts); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
	id := uuid.New().String()
	for range 2 {
		var made libraries.Library
		if status := ts.send(t, http.DefaultClient, ada.makes(id, "Documents"), &made); status != http.StatusOK || made.ID.String() != id || made.Name != "Documents" {
			t.Errorf("make: got %d, %+v", status, made)
		}
	}
	var renamed libraries.Library
	rename := request{method: "PATCH", path: "/libraries/" + id, bearer: ada.token, body: map[string]string{"name": "Papers"}}
	if status := ts.send(t, http.DefaultClient, rename, &renamed); status != http.StatusOK || renamed.Name != "Papers" {
		t.Errorf("rename: got %d, %+v", status, renamed)
	}
	if got := ada.list(t, ts); len(got) != 1 || got[0].ID.String() != id || got[0].Name != "Papers" {
		t.Errorf("got %+v", got)
	}
	if first, second := ada.key(t, ts, id), ada.key(t, ts, id); len(first) != 32 || !bytes.Equal(first, second) {
		t.Errorf("got keys of %d and %d bytes, or two different ones", len(first), len(second))
	}

	req, err := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/libraries/"+id+"/key", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+ada.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q", got)
	}
}

func TestBadLibraries(t *testing.T) {
	ts := newTestServer(t)
	ada := ts.signInAs(t, "ada@example.com")
	id := uuid.New().String()
	ts.want(t, http.DefaultClient, ada.makes(id, "Documents"), http.StatusOK)
	for _, bad := range []request{
		ada.makes(uuid.New().String(), " "),
		ada.makes(uuid.Nil().String(), "a"),
		ada.makes("nope", "a"),
		{method: "POST", path: "/libraries", bearer: ada.token, body: "text"},
		{method: "POST", path: "/libraries", bearer: ada.token, body: map[string]string{"id": id, "name": "a"}},
		{method: "PATCH", path: "/libraries/" + id, bearer: ada.token, body: "text"},
		{method: "PATCH", path: "/libraries/" + id, bearer: ada.token, body: map[string]string{"name": ""}},
	} {
		ts.want(t, http.DefaultClient, bad, http.StatusBadRequest)
	}
	for _, missing := range []request{
		{method: "PATCH", path: "/libraries/nope", bearer: ada.token, body: map[string]string{"name": "a"}},
		{method: "GET", path: "/libraries/nope/key", bearer: ada.token},
	} {
		ts.want(t, http.DefaultClient, missing, http.StatusNotFound)
	}
	if got := ada.list(t, ts); len(got) != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestSomebodyElsesLibrary(t *testing.T) {
	ts := newTestServer(t)
	ada, bo := ts.signInAs(t, "ada@example.com"), ts.signInAs(t, "bo@example.com")
	id := uuid.New().String()
	ts.want(t, http.DefaultClient, ada.makes(id, "Documents"), http.StatusOK)
	for _, r := range []request{
		bo.makes(id, "Mine"),
		{method: "PATCH", path: "/libraries/" + id, bearer: bo.token, body: map[string]string{"name": "Mine"}},
		{method: "GET", path: "/libraries/" + id + "/key", bearer: bo.token},
	} {
		ts.want(t, http.DefaultClient, r, http.StatusNotFound)
	}
	if got := bo.list(t, ts); len(got) != 0 {
		t.Errorf("Bo sees %+v", got)
	}
	if got := ada.list(t, ts); len(got) != 1 || got[0].Name != "Documents" {
		t.Errorf("Ada has %+v", got)
	}
}

// The daemon may still be making Ada's library when Bo signs in.
func TestLibraryForSomebodyElse(t *testing.T) {
	ts := newTestServer(t)
	ada, bo := ts.signInAs(t, "ada@example.com"), ts.signInAs(t, "bo@example.com")
	late := ada.makes(uuid.New().String(), "Documents")
	late.bearer = bo.token
	ts.want(t, http.DefaultClient, late, http.StatusConflict)
	if got := len(ada.list(t, ts)) + len(bo.list(t, ts)); got != 0 {
		t.Errorf("made %d", got)
	}
}

func TestLibrariesNeedSignIn(t *testing.T) {
	ts := newTestServer(t)
	for _, r := range []request{
		{method: "GET", path: "/libraries"},
		{method: "POST", path: "/libraries"},
		{method: "PATCH", path: "/libraries/x"},
		{method: "GET", path: "/libraries/x/key"},
	} {
		ts.want(t, http.DefaultClient, r, http.StatusUnauthorized)
	}
}

// lockedBuffer can be written to from many requests.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestKeysStayOutOfTheLog(t *testing.T) {
	var log lockedBuffer
	oldGin, oldGinErr, oldSlog := gin.DefaultWriter, gin.DefaultErrorWriter, slog.Default()
	gin.DefaultWriter, gin.DefaultErrorWriter = &log, &log
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer func() {
		gin.DefaultWriter, gin.DefaultErrorWriter = oldGin, oldGinErr
		slog.SetDefault(oldSlog)
	}()

	ts := newTestServer(t)
	ada := ts.signInAs(t, "ada@example.com")
	fine, broken := uuid.New().String(), uuid.New().String()
	ts.want(t, http.DefaultClient, ada.makes(fine, "Documents"), http.StatusOK)
	ts.want(t, http.DefaultClient, ada.makes(broken, "Broken"), http.StatusOK)
	ts.want(t, http.DefaultClient, request{method: "PATCH", path: "/libraries/" + fine, bearer: ada.token, body: map[string]string{"name": "Papers"}}, http.StatusOK)
	secrets := [][]byte{ada.key(t, ts, fine), ada.key(t, ts, broken), testMasterKey}
	for _, id := range []string{fine, broken} {
		var wrapped []byte
		if err := ts.db.QueryRow(t.Context(), `SELECT wrapped_key FROM libraries WHERE id = $1`, id).Scan(&wrapped); err != nil {
			t.Fatal(err)
		}
		secrets = append(secrets, wrapped)
	}
	if _, err := ts.db.Exec(t.Context(), `
		UPDATE libraries SET wrapped_key = (SELECT wrapped_key FROM libraries WHERE id = $1) WHERE id = $2`, fine, broken); err != nil {
		t.Fatal(err)
	}
	ts.want(t, http.DefaultClient, request{method: "GET", path: "/libraries/" + broken + "/key", bearer: ada.token}, http.StatusInternalServerError)

	got := log.String()
	if !strings.Contains(got, "/libraries/"+fine+"/key") || !strings.Contains(got, "library="+broken) {
		t.Errorf("the log misses the requests, or the library whose key is broken:\n%s", got)
	}
	for i, secret := range secrets {
		for _, form := range []string{
			string(secret), strings.Trim(strconv.Quote(string(secret)), `"`), fmt.Sprint(secret), // as slog and fmt write bytes
			hex.EncodeToString(secret), strings.ToUpper(hex.EncodeToString(secret)),
			base64.StdEncoding.EncodeToString(secret), base64.RawURLEncoding.EncodeToString(secret),
		} {
			if strings.Contains(got, form) {
				t.Errorf("secret %d is in the log", i)
			}
		}
	}
}
