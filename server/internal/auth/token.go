package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer = "renao"

	// Each kind of token has its own audience, so one can't pass for another.
	accessAudience = "access"
	loginAudience  = "login"

	minKeySize = 32
)

// Signer makes and checks the tokens the server hands out.
type Signer struct {
	key []byte
	now func() time.Time
}

// NewSigner returns a Signer that uses key, which must be at least 32 bytes.
func NewSigner(key []byte) (*Signer, error) {
	if len(key) < minKeySize {
		return nil, fmt.Errorf("signing key must be at least %d bytes, got %d", minKeySize, len(key))
	}
	return &Signer{key: key, now: time.Now}, nil
}

type accessClaims struct {
	SessionID string `json:"sid"`
	jwt.RegisteredClaims
}

func (s *Signer) accessToken(userID, sessionID uuid.UUID) (string, error) {
	return s.sign(accessClaims{
		SessionID:        sessionID.String(),
		RegisteredClaims: s.registered(accessAudience, userID.String(), AccessTokenTTL),
	})
}

// parseAccessToken returns the session that token was made for.
func (s *Signer) parseAccessToken(token string) (sessionID uuid.UUID, err error) {
	var claims accessClaims
	if err := s.parse(token, accessAudience, &claims); err != nil {
		return uuid.UUID{}, err
	}
	sessionID, err = uuid.Parse(claims.SessionID)
	if err != nil {
		return uuid.UUID{}, ErrInvalidToken
	}
	return sessionID, nil
}

// Login is a sign-in that is waiting for the provider to send the browser back.
type Login struct {
	Provider string     `json:"provider"`
	State    string     `json:"state"`
	Verifier string     `json:"verifier"`
	Device   DeviceType `json:"device"`

	// These are only set when a desktop or phone app started the sign-in.
	RedirectURI   string `json:"redirect_uri,omitempty"`
	AppState      string `json:"app_state,omitempty"`
	CodeChallenge string `json:"code_challenge,omitempty"`
}

type loginClaims struct {
	Login
	jwt.RegisteredClaims
}

// SignLogin packs login into a token that lasts for ttl.
func (s *Signer) SignLogin(login Login, ttl time.Duration) (string, error) {
	return s.sign(loginClaims{Login: login, RegisteredClaims: s.registered(loginAudience, "", ttl)})
}

// ParseLogin unpacks a token made by SignLogin.
func (s *Signer) ParseLogin(token string) (Login, error) {
	var claims loginClaims
	if err := s.parse(token, loginAudience, &claims); err != nil {
		return Login{}, err
	}
	return claims.Login, nil
}

func (s *Signer) registered(audience, subject string, ttl time.Duration) jwt.RegisteredClaims {
	now := s.now()
	return jwt.RegisteredClaims{
		Issuer:    issuer,
		Audience:  jwt.ClaimStrings{audience},
		Subject:   subject,
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
	}
}

func (s *Signer) sign(claims jwt.Claims) (string, error) {
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.key)
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}
	return token, nil
}

func (s *Signer) parse(token, audience string, claims jwt.Claims) error {
	_, err := jwt.ParseWithClaims(token, claims,
		func(*jwt.Token) (any, error) { return s.key, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(issuer),
		jwt.WithAudience(audience),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(s.now),
	)
	if err != nil {
		return errors.Join(ErrInvalidToken, err)
	}
	return nil
}

// A refresh token is the session's id and a secret, joined by a dot.

func newRefreshToken(sessionID uuid.UUID) string {
	return sessionID.String() + "." + rand.Text()
}

// nextRefreshToken returns the token that replaces token. It's always the same
// one, so a device that repeats a refresh gets the answer it missed. Only the
// server can work it out, because it depends on the key.
func (s *Signer) nextRefreshToken(sessionID uuid.UUID, token string) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte("refresh:" + token))
	return sessionID.String() + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func refreshTokenSession(token string) (uuid.UUID, error) {
	id, _, ok := strings.Cut(token, ".")
	if !ok {
		return uuid.UUID{}, ErrInvalidToken
	}
	sessionID, err := uuid.Parse(id)
	if err != nil {
		return uuid.UUID{}, ErrInvalidToken
	}
	return sessionID, nil
}

// hashToken returns what the database stores in place of a token. The tokens
// are random, so they don't need a slow password hash.
func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
