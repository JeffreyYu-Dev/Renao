package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

type memoryStore struct {
	mu      sync.Mutex
	token   string
	fail    error
	loadErr error
}

func (s *memoryStore) Load() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return "", s.loadErr
	}
	if s.token == "" {
		return "", ErrSignedOut
	}
	return s.token, nil
}

func (s *memoryStore) Save(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.token = token
	return nil
}

func (s *memoryStore) Delete() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = ""
	return nil
}

// A fakeServer accepts one refresh token at a time.
type fakeServer struct {
	mu        sync.Mutex
	challenge string
	valid     string // the refresh token that works
	refreshes int
	ended     []string
	requests  int
	down      bool   // answers everything with a 503
	replaced  func() // called when a refresh token is replaced, before the reply
	name      string // what the user changed their name to
	picture   string // the picture they chose
	chose     bool   // they've chosen or removed a picture
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if f.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var body map[string]string
	if r.Method == http.MethodPost {
		json.NewDecoder(r.Body).Decode(&body)
	}
	reply := func(refresh string) {
		f.valid = refresh
		json.NewEncoder(w).Encode(tokens{Access: "access-" + refresh, ExpiresIn: 900, Refresh: refresh})
	}
	switch r.URL.Path {
	case "/auth/token":
		if body["code"] != "code" || oauth2.S256ChallengeFromVerifier(body["code_verifier"]) != f.challenge {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply("signed-in")
	case "/auth/refresh":
		if body["refresh_token"] != f.valid {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.refreshes++
		if f.replaced != nil {
			f.replaced()
		}
		reply(f.valid + "+")
	case "/auth/logout":
		f.ended = append(f.ended, body["refresh_token"])
		w.WriteHeader(http.StatusNoContent)
	case "/me":
		if r.Header.Get("Authorization") != "Bearer access-"+f.valid {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPatch {
			json.NewDecoder(r.Body).Decode(&body)
			f.name = body["name"]
		}
		f.sendUser(w, r)
	case "/me/picture":
		if r.Header.Get("Authorization") != "Bearer access-"+f.valid {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.picture, f.chose = string(b), true
		f.sendUser(w, r)
	case "/pictures/1":
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		io.WriteString(w, f.picture)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeServer) sendUser(w http.ResponseWriter, r *http.Request) {
	user := User{ID: "1", Name: cmp.Or(f.name, "Ada"), Email: "ada@example.com", OwnPicture: f.chose}
	if f.picture != "" {
		user.Picture = "http://" + r.Host + "/pictures/1"
	}
	json.NewEncoder(w).Encode(user)
}

func newTestClient(t *testing.T, stored string) (*Client, *fakeServer, *memoryStore) {
	t.Helper()
	fake := &fakeServer{valid: stored}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryStore{token: stored}
	return New(u, store), fake, store
}

// answer acts as the browser: it comes back to the daemon with the given result.
func (f *fakeServer) answer(t *testing.T, key, value string) func(string) error {
	return func(login string) error {
		u, err := url.Parse(login)
		if err != nil {
			return err
		}
		q := u.Query()
		if u.Path != "/auth/github" || q.Get("client") != "desktop" {
			t.Errorf("login URL = %s", login)
		}
		f.mu.Lock()
		f.challenge = q.Get("code_challenge")
		f.mu.Unlock()

		for _, visit := range []struct {
			state string
			want  int
		}{{"guess", http.StatusBadRequest}, {q.Get("state"), http.StatusOK}} {
			resp, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{key: {value}, "state": {visit.state}}.Encode())
			if err != nil {
				return err
			}
			resp.Body.Close()
			if resp.StatusCode != visit.want {
				t.Errorf("state %q: got %d, want %d", visit.state, resp.StatusCode, visit.want)
			}
		}
		return nil
	}
}

func TestSignIn(t *testing.T) {
	client, fake, store := newTestClient(t, "")
	if _, err := client.Me(t.Context()); !errors.Is(err, ErrSignedOut) {
		t.Fatalf("before signing in: got %v, want ErrSignedOut", err)
	}
	if err := client.SignIn(t.Context(), "github", fake.answer(t, "code", "code")); err != nil {
		t.Fatal(err)
	}
	if store.token != "signed-in" {
		t.Errorf("stored %q", store.token)
	}
	user, err := client.Me(t.Context())
	if err != nil || user.Email != "ada@example.com" {
		t.Errorf("Me = %+v, %v", user, err)
	}

	if err := client.SignOut(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Me(t.Context()); !errors.Is(err, ErrSignedOut) || store.token != "" {
		t.Errorf("after signing out: got %v, stored %q", err, store.token)
	}
}

func TestSignInReplacesOldSession(t *testing.T) {
	client, fake, _ := newTestClient(t, "old")
	if err := client.SignIn(t.Context(), "github", fake.answer(t, "code", "code")); err != nil {
		t.Fatal(err)
	}
	if len(fake.ended) != 1 || fake.ended[0] != "old" {
		t.Errorf("ended %q, want the old session", fake.ended)
	}
}

func TestSignInFails(t *testing.T) {
	for reason, want := range map[string]string{
		"access_denied":    "cancelled",
		"unverified_email": "verify your email",
		"server_error":     "server_error",
	} {
		client, fake, store := newTestClient(t, "")
		err := client.SignIn(t.Context(), "github", fake.answer(t, "error", reason))
		if err == nil || !strings.Contains(err.Error(), want) || store.token != "" {
			t.Errorf("%s: got %v, stored %q", reason, err, store.token)
		}
	}

	client, fake, store := newTestClient(t, "")
	store.fail = errors.New("keychain is locked")
	if err := client.SignIn(t.Context(), "github", fake.answer(t, "code", "code")); !errors.Is(err, store.fail) {
		t.Errorf("got %v, want the keychain's error", err)
	}
	if len(fake.ended) != 1 || fake.ended[0] != "signed-in" {
		t.Errorf("ended %q, want the session that couldn't be saved", fake.ended)
	}
}

func TestSignInStopsWaiting(t *testing.T) {
	client, _, _ := newTestClient(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	err := client.SignIn(ctx, "github", func(string) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
}

func TestAccessTokenRefreshes(t *testing.T) {
	client, fake, store := newTestClient(t, "r")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if token, err := client.AccessToken(t.Context()); err != nil || token != "access-r+" {
				t.Errorf("AccessToken = %q, %v", token, err)
			}
		})
	}
	wg.Wait()
	if fake.refreshes != 1 || store.token != "r+" {
		t.Errorf("refreshed %d times, stored %q, want once", fake.refreshes, store.token)
	}

	client.expires = time.Now().Add(refreshEarly)
	if token, err := client.AccessToken(t.Context()); err != nil || token != "access-r++" {
		t.Errorf("about to expire: AccessToken = %q, %v", token, err)
	}
}

func TestSessionEndedElsewhere(t *testing.T) {
	client, fake, store := newTestClient(t, "r")
	fake.valid = "someone else"
	if _, err := client.AccessToken(t.Context()); !errors.Is(err, ErrSignedOut) || store.token != "" {
		t.Errorf("got %v, stored %q, want signed out", err, store.token)
	}
}

func TestSignOutOffline(t *testing.T) {
	store := &memoryStore{token: "r"}
	client := New(&url.URL{Scheme: "http", Host: "127.0.0.1:1"}, store)
	if _, err := client.AccessToken(t.Context()); err == nil || store.token != "r" {
		t.Errorf("a server that's down: got %v, stored %q, want the token kept", err, store.token)
	}
	if err := client.SignOut(t.Context()); err == nil || store.token != "" {
		t.Errorf("SignOut = %v, stored %q, want an error and no token", err, store.token)
	}
}

// The clock that measures time spent running can stop while the computer sleeps,
// so an access token may have expired without the Client knowing.
func TestAccessTokenExpiredEarly(t *testing.T) {
	client, _, store := newTestClient(t, "r")
	if _, err := client.AccessToken(t.Context()); err != nil {
		t.Fatal(err)
	}
	if client.expires != client.expires.Round(0) {
		t.Error("the expiry should go by the time of day")
	}

	client.access = "expired"
	user, err := client.Me(t.Context())
	if err != nil || user.Name != "Ada" || store.token != "r++" {
		t.Errorf("Me = %+v, %v, stored %q, want a refresh", user, err, store.token)
	}
}

// The server replaces the token even if nobody waits for the reply any more. Then
// losing the new one would end the session.
func TestRefreshOutlivesCaller(t *testing.T) {
	client, fake, store := newTestClient(t, "r")
	ctx, cancel := context.WithCancel(t.Context())
	fake.replaced = func() {
		cancel()
		time.Sleep(20 * time.Millisecond) // for the client to notice
	}
	client.AccessToken(ctx)
	if store.token != "r+" {
		t.Errorf("stored %q, want the new token", store.token)
	}
}
