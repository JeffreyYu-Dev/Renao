package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

type token string

func (t token) AccessToken(context.Context) (string, error) {
	if t == "" {
		return "", errNoToken
	}
	return string(t), nil
}

func (t token) Forget(string) {}

var errNoToken = errors.New("no token")

func newClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return New(address, token("ada's token"), 0)
}

func TestCalls(t *testing.T) {
	var got, body string
	reply := ""
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r.Method+" "+r.URL.EscapedPath(), string(b)
		if r.Header.Get("Authorization") != "Bearer ada's token" {
			t.Errorf("Authorization is %q", r.Header.Get("Authorization"))
		}
		io.WriteString(w, reply)
	})

	reply = `{"libraries": [{"id": "1", "name": "Documents", "created_at": "2026-12-30T00:00:00Z"}, {"id": "2", "name": "Music"}]}`
	list, err := c.Libraries(t.Context())
	if want := []Library{{"1", "Documents"}, {"2", "Music"}}; err != nil || !slices.Equal(list, want) || got != "GET /libraries" || body != "" {
		t.Errorf("%s: got %v, %v", got, list, err)
	}

	reply = `{"id": "1", "name": "Documents"}`
	if err := c.MakeLibrary(t.Context(), "ada", Library{"1", "Documents"}); err != nil || got != "POST /libraries" {
		t.Errorf("%s: %v", got, err)
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(body), &sent); err != nil || len(sent) != 3 || sent["id"] != "1" || sent["user_id"] != "ada" || sent["name"] != "Documents" {
		t.Errorf("sent %s", body)
	}

	reply = `{"key": "AAEC"}`
	if key, err := c.LibraryKey(t.Context(), "1"); err != nil || string(key) != "\x00\x01\x02" || got != "GET /libraries/1/key" {
		t.Errorf("%s: got %v, %v", got, key, err)
	}
	if _, err := c.LibraryKey(t.Context(), "../x"); err != nil || got != "GET /libraries/..%2Fx/key" {
		t.Errorf("an odd id went to %s, %v", got, err)
	}
}

func TestErrors(t *testing.T) {
	status := 0
	c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, "secret")
	})
	known := []error{ErrSignedOut, ErrNotFound, ErrSomebodyElse}
	for code, want := range map[int]error{401: ErrSignedOut, 404: ErrNotFound, 409: ErrSomebodyElse, 500: nil, 200: nil} {
		status = code
		_, listErr := c.Libraries(t.Context())
		_, keyErr := c.LibraryKey(t.Context(), "1")
		for _, err := range []error{listErr, keyErr} {
			if err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "ada's token") || !strings.Contains(err.Error(), "/libraries") {
				t.Errorf("%d: got %v", code, err)
			}
			for _, one := range known {
				if errors.Is(err, one) != (one == want) {
					t.Errorf("%d: got %v, want %v", code, err, want)
				}
			}
		}
	}
	c.tokens = token("")
	if _, err := c.Libraries(t.Context()); !errors.Is(err, errNoToken) {
		t.Errorf("without a token: got %v", err)
	}
}

// renewed gives out a new token once the last one is forgotten.
type renewed struct{ n int }

func (r *renewed) AccessToken(context.Context) (string, error) { return fmt.Sprint("token ", r.n), nil }

func (r *renewed) Forget(token string) {
	if token == fmt.Sprint("token ", r.n) {
		r.n++
	}
}

func TestRefusedToken(t *testing.T) {
	accepted, calls := "Bearer token 1", 0
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body); body["name"] != "Documents" {
			t.Errorf("call %d sent %v", calls, body)
		}
		if r.Header.Get("Authorization") != accepted {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{}`)
	})
	c.tokens = &renewed{}
	if err := c.MakeLibrary(t.Context(), "ada", Library{"1", "Documents"}); err != nil || calls != 2 {
		t.Errorf("got %v after %d calls", err, calls)
	}
	accepted, calls = "none", 0
	if err := c.MakeLibrary(t.Context(), "ada", Library{"1", "Documents"}); !errors.Is(err, ErrSignedOut) || calls != 2 {
		t.Errorf("none is accepted: got %v after %d calls", err, calls)
	}
}
