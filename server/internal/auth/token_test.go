package auth

import (
	"errors"
	"testing"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

func newTestSigner(t *testing.T, key string) *Signer {
	t.Helper()
	signer, err := NewSigner([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

const (
	testKey  = "0123456789abcdef0123456789abcdef"
	otherKey = "fedcba9876543210fedcba9876543210"
)

func TestNewSignerRejectsShortKey(t *testing.T) {
	if _, err := NewSigner([]byte("short")); err == nil {
		t.Error("a short key was accepted")
	}
}

func TestAccessToken(t *testing.T) {
	signer := newTestSigner(t, testKey)
	userID, sessionID := uuid.New(), uuid.New()
	token, err := signer.accessToken(userID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := signer.parseAccessToken(token)
	if err != nil || got != sessionID {
		t.Errorf("parseAccessToken = %v, %v, want %v", got, err, sessionID)
	}

	signer.now = func() time.Time { return time.Now().Add(AccessTokenTTL + time.Second) }
	if _, err := signer.parseAccessToken(token); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("expired token: got %v, want ErrInvalidToken", err)
	}
}

func TestParseAccessTokenRejects(t *testing.T) {
	signer := newTestSigner(t, testKey)
	claims := accessClaims{
		SessionID:        uuid.New().String(),
		RegisteredClaims: signer.registered(accessAudience, "", time.Hour),
	}
	signed := func(method jwt.SigningMethod, claims jwt.Claims, key any) string {
		token, err := jwt.NewWithClaims(method, claims).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	forever := claims
	forever.ExpiresAt = nil
	login, err := signer.SignLogin(Login{Provider: "github"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	for name, token := range map[string]string{
		"empty":           "",
		"garbage":         "a.b.c",
		"wrong key":       signed(jwt.SigningMethodHS256, claims, []byte(otherKey)),
		"no signature":    signed(jwt.SigningMethodNone, claims, jwt.UnsafeAllowNoneSignatureType),
		"wrong algorithm": signed(jwt.SigningMethodHS512, claims, []byte(testKey)),
		"no expiry":       signed(jwt.SigningMethodHS256, forever, []byte(testKey)),
		"login token":     login,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := signer.parseAccessToken(token); !errors.Is(err, ErrInvalidToken) {
				t.Errorf("got %v, want ErrInvalidToken", err)
			}
		})
	}
}

func TestLogin(t *testing.T) {
	signer := newTestSigner(t, testKey)
	want := Login{Provider: "github", State: "s", Verifier: "v", Device: Desktop, RedirectURI: "http://127.0.0.1:1/callback"}
	token, err := signer.SignLogin(want, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := signer.ParseLogin(token); err != nil || got != want {
		t.Errorf("ParseLogin = %+v, %v, want %+v", got, err, want)
	}

	access, err := signer.accessToken(uuid.New(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signer.ParseLogin(access); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("access token as login: got %v, want ErrInvalidToken", err)
	}
}
