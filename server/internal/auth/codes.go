package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

// CreateLoginCode returns a one-time code that an app can swap for a session.
// challenge is the PKCE S256 challenge the app started the sign-in with.
func (s *Service) CreateLoginCode(ctx context.Context, userID uuid.UUID, device DeviceType, challenge string) (string, error) {
	code := rand.Text()
	_, err := s.db.Exec(ctx, `
		INSERT INTO login_codes (code_hash, user_id, device_type, code_challenge, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		hashToken(code), userID, device, challenge, s.now().Add(loginCodeTTL))
	if err != nil {
		return "", fmt.Errorf("create login code: %w", err)
	}
	return code, nil
}

// RedeemLoginCode swaps a code for a session on the device called deviceName. A
// code works once, even if the verifier turns out to be wrong.
func (s *Service) RedeemLoginCode(ctx context.Context, code, verifier, deviceName string) (Tokens, error) {
	var (
		userID    uuid.UUID
		device    DeviceType
		challenge string
		expiresAt time.Time
	)
	err := s.db.QueryRow(ctx, `
		DELETE FROM login_codes WHERE code_hash = $1
		RETURNING user_id, device_type, code_challenge, expires_at`,
		hashToken(code),
	).Scan(&userID, &device, &challenge, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tokens{}, ErrInvalidToken
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("redeem login code: %w", err)
	}

	got := oauth2.S256ChallengeFromVerifier(verifier)
	if !s.now().Before(expiresAt) || subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) != 1 {
		return Tokens{}, ErrInvalidToken
	}
	return s.StartSession(ctx, userID, device, deviceName)
}
