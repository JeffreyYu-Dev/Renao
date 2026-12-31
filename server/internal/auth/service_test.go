package auth

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"golang.org/x/oauth2"

	"server/internal/database/databasetest"
)

// A testService has a clock that only moves when a test moves it.
type testService struct {
	*Service
	clock time.Time
}

func newTestService(t *testing.T) *testService {
	t.Helper()
	ts := &testService{clock: time.Now()}
	ts.Service = NewService(databasetest.New(t), newTestSigner(t, testKey))
	now := func() time.Time { return ts.clock }
	ts.now, ts.signer.now = now, now
	return ts
}

var ada = Profile{Provider: "github", ID: "1", Name: "Ada", Email: "Ada@Example.com"}

func (ts *testService) signIn(t *testing.T, profile Profile) uuid.UUID {
	t.Helper()
	id, err := ts.SignIn(t.Context(), profile)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (ts *testService) start(t *testing.T, userID uuid.UUID, name string) Tokens {
	t.Helper()
	tokens, err := ts.StartSession(t.Context(), userID, Desktop, name)
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

func (ts *testService) refresh(t *testing.T, token string) Tokens {
	t.Helper()
	tokens, err := ts.Refresh(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

func wantInvalid(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrInvalidToken) {
		t.Errorf("%s: got %v, want ErrInvalidToken", what, err)
	}
}

func TestSignInKeepsOneUser(t *testing.T) {
	ts := newTestService(t)
	first := ts.signIn(t, ada)

	renamed := ada
	renamed.Name = "Ada L"
	if got := ts.signIn(t, renamed); got != first {
		t.Error("signing in again made another user")
	}
	google := Profile{Provider: "google", ID: "g1", Name: "Ada L", Email: "ada@example.com"}
	if got := ts.signIn(t, google); got != first {
		t.Error("the same email from Google made another user")
	}
	other := Profile{Provider: "github", ID: "2", Name: "Bob", Email: "bob@example.com"}
	if got := ts.signIn(t, other); got == first {
		t.Error("a different person got the same user")
	}

	id, err := ts.Authenticate(t.Context(), ts.start(t, first, "Mac").Access)
	if err != nil {
		t.Fatal(err)
	}
	if id.User.Name != "Ada L" || id.User.Email != "ada@example.com" {
		t.Errorf("user = %+v", id.User)
	}
}

func TestSignInNeedsVerifiedEmail(t *testing.T) {
	ts := newTestService(t)
	if _, err := ts.SignIn(t.Context(), Profile{Provider: "github", ID: "1", Name: "Ada"}); !errors.Is(err, ErrUnverifiedEmail) {
		t.Errorf("got %v, want ErrUnverifiedEmail", err)
	}
	var users int
	if err := ts.db.QueryRow(t.Context(), `SELECT count(*) FROM users`).Scan(&users); err != nil || users != 0 {
		t.Errorf("users = %d, %v, want 0", users, err)
	}
}

func TestSignInTwiceAtOnce(t *testing.T) {
	ts := newTestService(t)
	var ids [8]uuid.UUID
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			id, err := ts.SignIn(t.Context(), ada)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("one person became several users: %v", ids)
		}
	}
}

func TestRefresh(t *testing.T) {
	ts := newTestService(t)
	first := ts.start(t, ts.signIn(t, ada), "Mac")

	ts.clock = ts.clock.Add(AccessTokenTTL + time.Second)
	_, err := ts.Authenticate(t.Context(), first.Access)
	wantInvalid(t, "expired access token", err)

	second := ts.refresh(t, first.Refresh)
	if second.Refresh == first.Refresh {
		t.Error("the refresh token wasn't replaced")
	}
	if _, err := ts.Authenticate(t.Context(), second.Access); err != nil {
		t.Errorf("new access token: %v", err)
	}
}

func TestRefreshAtOnce(t *testing.T) {
	ts := newTestService(t)
	tokens := ts.start(t, ts.signIn(t, ada), "Mac")

	var got [8]string
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() {
			next, err := ts.Refresh(t.Context(), tokens.Refresh)
			if err != nil {
				t.Error(err)
			}
			got[i] = next.Refresh
		})
	}
	wg.Wait()
	for _, token := range got {
		if token != got[0] {
			t.Fatal("refreshes at once got different tokens")
		}
	}
	ts.refresh(t, got[0]) // and the token they got works
}

func TestRefreshReuseEndsSession(t *testing.T) {
	for name, refreshes := range map[string]int{"last token": 1, "older token": 3} {
		t.Run(name, func(t *testing.T) {
			ts := newTestService(t)
			stolen := ts.start(t, ts.signIn(t, ada), "Mac").Refresh
			latest := Tokens{Refresh: stolen}
			for range refreshes {
				latest = ts.refresh(t, latest.Refresh)
			}
			ts.clock = ts.clock.Add(refreshGrace)

			_, err := ts.Refresh(t.Context(), stolen)
			wantInvalid(t, "reused token", err)
			_, err = ts.Authenticate(t.Context(), latest.Access)
			wantInvalid(t, "access after reuse", err)
			_, err = ts.Refresh(t.Context(), latest.Refresh)
			wantInvalid(t, "refresh after reuse", err)
		})
	}
}

func TestRefreshExpires(t *testing.T) {
	ts := newTestService(t)
	tokens := ts.start(t, ts.signIn(t, ada), "Mac")
	ts.clock = ts.clock.Add(RefreshTokenTTL)
	_, err := ts.Refresh(t.Context(), tokens.Refresh)
	wantInvalid(t, "expired refresh token", err)

	if err := ts.DeleteExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	var sessions int
	if err := ts.db.QueryRow(t.Context(), `SELECT count(*) FROM sessions`).Scan(&sessions); err != nil || sessions != 0 {
		t.Errorf("sessions = %d, %v, want 0", sessions, err)
	}
}

func TestRefreshRejectsGarbage(t *testing.T) {
	ts := newTestService(t)
	for _, token := range []string{"", ".", "nope", "nope.secret", uuid.New().String() + ".secret"} {
		_, err := ts.Refresh(t.Context(), token)
		wantInvalid(t, token, err)
	}
}

func TestSignOutEndsOneDevice(t *testing.T) {
	ts := newTestService(t)
	userID := ts.signIn(t, ada)
	mac, phone := ts.start(t, userID, "Mac"), ts.start(t, userID, "Phone")

	if err := ts.SignOut(t.Context(), mac.Refresh); err != nil {
		t.Fatal(err)
	}
	_, err := ts.Authenticate(t.Context(), mac.Access)
	wantInvalid(t, "signed-out device", err)
	if _, err := ts.Authenticate(t.Context(), phone.Access); err != nil {
		t.Errorf("other device: %v", err)
	}
	if err := ts.SignOut(t.Context(), mac.Refresh); err != nil {
		t.Errorf("signing out twice: %v", err)
	}

	if err := ts.SignOutAll(t.Context(), userID); err != nil {
		t.Fatal(err)
	}
	_, err = ts.Authenticate(t.Context(), phone.Access)
	wantInvalid(t, "after signing out everywhere", err)
}

func TestSessions(t *testing.T) {
	ts := newTestService(t)
	adaID := ts.signIn(t, ada)
	bobID := ts.signIn(t, Profile{Provider: "github", ID: "2", Name: "Bob", Email: "bob@example.com"})
	ts.start(t, adaID, "Mac")
	ts.clock = ts.clock.Add(time.Minute)
	ts.start(t, adaID, "\x00 \n")
	ts.start(t, bobID, "Bob's PC")

	sessions, err := ts.Sessions(t.Context(), adaID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].DeviceName != "Computer" || sessions[1].DeviceName != "Mac" {
		t.Fatalf("sessions = %+v", sessions)
	}

	if err := ts.EndSession(t.Context(), bobID, sessions[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Bob ending Ada's session: got %v, want ErrNotFound", err)
	}
	signedIn := func(what string, id uuid.UUID, want bool) {
		t.Helper()
		if got, err := ts.SignedIn(t.Context(), id); err != nil || got != want {
			t.Errorf("%s: signed in is %t, %v", what, got, err)
		}
	}
	ended := sessions[0].ID
	signedIn("a session", ended, true)
	if err := ts.EndSession(t.Context(), adaID, ended); err != nil {
		t.Errorf("Ada ending her session: %v", err)
	}
	signedIn("one that was ended", ended, false)
	signedIn("an unknown one", uuid.New(), false)
	signedIn("another", sessions[1].ID, true)
	defer func() {
		ts.clock = sessions[0].ExpiresAt
		signedIn("one that ran out", sessions[0].ID, false)
	}()
	if sessions, err = ts.Sessions(t.Context(), adaID); err != nil || len(sessions) != 1 {
		t.Errorf("sessions = %+v, %v, want one", sessions, err)
	}
}

func TestLoginCode(t *testing.T) {
	ts := newTestService(t)
	userID := ts.signIn(t, ada)
	verifier := oauth2.GenerateVerifier()
	newCode := func() string {
		code, err := ts.CreateLoginCode(t.Context(), userID, Mobile, oauth2.S256ChallengeFromVerifier(verifier))
		if err != nil {
			t.Fatal(err)
		}
		return code
	}

	code := newCode()
	tokens, err := ts.RedeemLoginCode(t.Context(), code, verifier, strings.Repeat("é", 200))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Authenticate(t.Context(), tokens.Access); err != nil {
		t.Error(err)
	}
	_, err = ts.RedeemLoginCode(t.Context(), code, verifier, "Phone")
	wantInvalid(t, "used code", err)

	_, err = ts.RedeemLoginCode(t.Context(), newCode(), oauth2.GenerateVerifier(), "Phone")
	wantInvalid(t, "wrong verifier", err)

	code = newCode()
	ts.clock = ts.clock.Add(loginCodeTTL)
	_, err = ts.RedeemLoginCode(t.Context(), code, verifier, "Phone")
	wantInvalid(t, "expired code", err)
}
