package session

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"
)

var ada = User{ID: "1", Name: "Ada", Email: "ada@example.com"}

func newTestAccount(t *testing.T, stored string) (*Account, *fakeServer, *memoryStore) {
	t.Helper()
	client, fake, store := newTestClient(t, stored)
	account := NewAccount(client)
	account.firstRetry = 10 * time.Millisecond
	t.Cleanup(account.Close)
	return account, fake, store
}

func (f *fakeServer) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeServer) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (s *memoryStore) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

func (s *memoryStore) setLoadErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadErr = err
}

// expect reads the next status and compares it.
func expect(t *testing.T, statuses <-chan Status, want Status) {
	t.Helper()
	select {
	case got, open := <-statuses:
		if !open || got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no status, want %+v", want)
	}
}

func startSignIn(t *testing.T, account *Account) (page string) {
	t.Helper()
	page, err := account.StartSignIn("github")
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func TestAccountSignIn(t *testing.T) {
	account, fake, store := newTestAccount(t, "")
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SignedOut})

	page := startSignIn(t, account)
	expect(t, statuses, Status{State: SigningIn})
	expect(t, account.Watch(t.Context()), Status{State: SigningIn})

	if err := fake.answer(t, "code", "code")(page); err != nil {
		t.Fatal(err)
	}
	expect(t, statuses, Status{State: SignedIn, User: ada})
	if got := store.current(); got != "signed-in" {
		t.Errorf("stored %q", got)
	}
}

func TestAccountSignInFails(t *testing.T) {
	for reason, want := range map[string]Failure{
		"access_denied":    Cancelled,
		"unverified_email": EmailNotVerified,
		"server_error":     OtherFailure,
	} {
		t.Run(reason, func(t *testing.T) {
			account, fake, _ := newTestAccount(t, "r")
			statuses := account.Watch(t.Context())
			expect(t, statuses, Status{State: SignedIn, User: ada})

			page := startSignIn(t, account)
			expect(t, statuses, Status{State: SigningIn})
			if err := fake.answer(t, "error", reason)(page); err != nil {
				t.Fatal(err)
			}
			expect(t, statuses, Status{State: SignedIn, User: ada, Failure: want})

			startSignIn(t, account)
			expect(t, statuses, Status{State: SigningIn})
		})
	}
}

// Nobody has asked who is signed in before the sign-in fails.
func TestAccountSignInFailsUnwatched(t *testing.T) {
	account, fake, _ := newTestAccount(t, "")
	page := startSignIn(t, account)
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SigningIn})
	if err := fake.answer(t, "error", "access_denied")(page); err != nil {
		t.Fatal(err)
	}
	expect(t, statuses, Status{State: SignedOut, Failure: Cancelled})
}

func TestAccountSignInTimesOut(t *testing.T) {
	account, _, _ := newTestAccount(t, "")
	account.client.loginTimeout = 10 * time.Millisecond
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SignedOut})
	startSignIn(t, account)
	for status := range statuses {
		if status.State == SigningIn {
			continue
		}
		if want := (Status{State: SignedOut, Failure: TimedOut}); status != want {
			t.Errorf("got %+v, want %+v", status, want)
		}
		break
	}
}

func TestAccountSignInAgain(t *testing.T) {
	account, fake, _ := newTestAccount(t, "")
	first := startSignIn(t, account)
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SigningIn})

	second := startSignIn(t, account)
	if resp, err := http.Get(redirect(t, first)); err == nil {
		resp.Body.Close()
		t.Error("the first sign-in still answers")
	}
	if err := fake.answer(t, "code", "code")(second); err != nil {
		t.Fatal(err)
	}
	expect(t, statuses, Status{State: SignedIn, User: ada})
}

// redirect returns where the browser comes back to from a sign-in page.
func redirect(t *testing.T, page string) string {
	t.Helper()
	u, err := url.Parse(page)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("redirect_uri")
}

func TestAccountSignOut(t *testing.T) {
	for _, test := range []struct {
		name, stored string
		down, want   bool
	}{
		{"signed in", "r", false, true},
		{"server down", "r", true, false},
		{"signed out", "", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			account, fake, store := newTestAccount(t, test.stored)
			fake.setDown(test.down)
			ended, err := account.SignOut(t.Context())
			if err != nil || ended != test.want {
				t.Errorf("SignOut = %t, %v, want %t", ended, err, test.want)
			}
			if got := store.current(); got != "" {
				t.Errorf("stored %q, want nothing", got)
			}
			expect(t, account.Watch(t.Context()), Status{State: SignedOut})
		})
	}
}

func TestAccountSignOutDuringSignIn(t *testing.T) {
	account, _, store := newTestAccount(t, "")
	page := startSignIn(t, account)
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SigningIn})

	if _, err := account.SignOut(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, statuses, Status{State: SignedOut})
	if resp, err := http.Get(redirect(t, page)); err == nil {
		resp.Body.Close()
		t.Error("the sign-in still answers")
	}
	if got := store.current(); got != "" {
		t.Errorf("stored %q, want nothing", got)
	}
}

func TestAccountUnavailable(t *testing.T) {
	for name, set := range map[string]func(*fakeServer, *memoryStore, bool){
		"server": func(f *fakeServer, _ *memoryStore, broken bool) { f.setDown(broken) },
		"keychain": func(_ *fakeServer, s *memoryStore, broken bool) {
			if broken {
				s.setLoadErr(errors.New("keychain is locked"))
			} else {
				s.setLoadErr(nil)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			account, fake, store := newTestAccount(t, "r")
			set(fake, store, true)
			statuses := account.Watch(t.Context())
			expect(t, statuses, Status{State: Unavailable})
			if got := store.current(); got != "r" {
				t.Errorf("stored %q, want the token kept", got)
			}
			set(fake, store, false)
			expect(t, statuses, Status{State: SignedIn, User: ada})

			// Someone who was known before is still known.
			set(fake, store, true)
			account.client.forget(account.client.access)
			expect(t, account.Watch(t.Context()), Status{State: Unavailable, User: ada})
		})
	}
}

func TestAccountUnreachable(t *testing.T) {
	store := &memoryStore{token: "r"}
	account := NewAccount(New(&url.URL{Scheme: "http", Host: "127.0.0.1:1"}, store))
	t.Cleanup(account.Close)
	expect(t, account.Watch(t.Context()), Status{State: Unavailable})
	if got := store.current(); got != "r" {
		t.Errorf("stored %q, want the token kept", got)
	}
}

func TestAccountRetriesOnlyWhileWatched(t *testing.T) {
	account, fake, _ := newTestAccount(t, "r")
	fake.setDown(true)
	ctx, cancel := context.WithCancel(t.Context())
	statuses := account.Watch(ctx)
	expect(t, statuses, Status{State: Unavailable})
	time.Sleep(10 * account.firstRetry)
	if got := fake.requestCount(); got < 3 {
		t.Errorf("%d requests while watched, want retries", got)
	}

	cancel()
	for range statuses { // until it's closed
	}
	before := fake.requestCount()
	time.Sleep(10 * account.firstRetry)
	if after := fake.requestCount(); after != before {
		t.Errorf("%d requests after nobody watched", after-before)
	}
}

func TestAccountEndedElsewhere(t *testing.T) {
	account, fake, _ := newTestAccount(t, "r")
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SignedIn, User: ada})

	fake.mu.Lock()
	fake.valid = "someone else"
	fake.mu.Unlock()
	account.client.forget(account.client.access)
	if _, err := account.AccessToken(t.Context()); !errors.Is(err, ErrSignedOut) {
		t.Errorf("AccessToken: got %v, want ErrSignedOut", err)
	}
	expect(t, statuses, Status{State: SignedOut})
}

func TestAccountSlowWatcher(t *testing.T) {
	account, _, _ := newTestAccount(t, "")
	slow, quick := account.Watch(t.Context()), account.Watch(t.Context())
	expect(t, quick, Status{State: SignedOut})
	startSignIn(t, account)
	expect(t, quick, Status{State: SigningIn})
	if _, err := account.SignOut(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, quick, Status{State: SignedOut})
	startSignIn(t, account)
	expect(t, quick, Status{State: SigningIn})
	time.Sleep(10 * time.Millisecond) // for slow to notice
	expect(t, slow, Status{State: SigningIn})
}

func TestAccountClose(t *testing.T) {
	account, _, _ := newTestAccount(t, "")
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SignedOut})
	startSignIn(t, account)
	account.Close()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-statuses:
			if !open {
				return
			}
		case <-deadline:
			t.Fatal("Close didn't end Watch")
		}
	}
}

// An answer that comes too late is dropped, but the one after it still counts.
func TestAccountLateAnswer(t *testing.T) {
	account, _, _ := newTestAccount(t, "")
	_, early := account.status()
	account.update(func() {})
	_, now := account.status()
	account.learn(early, Status{State: SignedOut})
	account.learn(now, Status{State: SignedIn, User: ada})
	if got, _ := account.status(); got != (Status{State: SignedIn, User: ada}) {
		t.Errorf("got %+v, want the newer answer", got)
	}
}

func TestForget(t *testing.T) {
	account, _, _ := newTestAccount(t, "r")
	token := func() string {
		t.Helper()
		token, err := account.AccessToken(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	first := token()
	account.Forget("another")
	if got := token(); got != first {
		t.Errorf("forgetting another token gave %q", got)
	}
	account.Forget(first)
	second := token()
	if second == first {
		t.Error("the refused token is still in use")
	}
	account.Forget(first) // late
	if got := token(); got != second {
		t.Errorf("a newer token was forgotten, and now it's %q", got)
	}
}
