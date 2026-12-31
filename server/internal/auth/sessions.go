package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"uuid"

	"github.com/jackc/pgx/v5"
)

const maxDeviceName = 100

// Session is one signed-in device.
type Session struct {
	ID         uuid.UUID  `json:"id"`
	DeviceName string     `json:"device_name"`
	DeviceType DeviceType `json:"device_type"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt time.Time  `json:"last_used_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
}

// Tokens are what a device needs to stay signed in.
type Tokens struct {
	Access  string
	Refresh string
}

// Identity is who a request comes from, and the session it was made with.
type Identity struct {
	User      User
	SessionID uuid.UUID
	Device    string // its name
}

// StartSession signs a device in.
func (s *Service) StartSession(ctx context.Context, userID uuid.UUID, device DeviceType, name string) (Tokens, error) {
	sessionID := uuid.New()
	refresh := newRefreshToken(sessionID)
	now := s.now()
	_, err := s.db.Exec(ctx, `
		INSERT INTO sessions (id, user_id, device_name, device_type, refresh_token_hash,
			refreshed_at, created_at, last_used_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6, $6, $7)`,
		sessionID, userID, cleanDeviceName(name, device), device, hashToken(refresh), now, now.Add(RefreshTokenTTL))
	if err != nil {
		return Tokens{}, fmt.Errorf("start session: %w", err)
	}
	return s.tokens(userID, sessionID, refresh)
}

// Refresh swaps a refresh token for new tokens. If the token was replaced a
// while ago, someone else may have a copy, so the session ends.
func (s *Service) Refresh(ctx context.Context, token string) (Tokens, error) {
	sessionID, err := refreshTokenSession(token)
	if err != nil {
		return Tokens{}, err
	}

	var (
		userID uuid.UUID
		valid  bool
		now    = s.now()
		hash   = hashToken(token)
		next   = s.signer.nextRefreshToken(sessionID, token)
	)
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var (
			current, previous []byte
			refreshedAt       time.Time
		)
		err := tx.QueryRow(ctx, `
			SELECT user_id, refresh_token_hash, previous_refresh_hash, refreshed_at
			FROM sessions
			WHERE id = $1 AND revoked_at IS NULL AND expires_at > $2
			FOR UPDATE`,
			sessionID, now,
		).Scan(&userID, &current, &previous, &refreshedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}

		switch {
		case bytes.Equal(hash, current):
			valid = true
			_, err = tx.Exec(ctx, `
				UPDATE sessions
				SET refresh_token_hash = $2, previous_refresh_hash = $3,
					refreshed_at = $4, last_used_at = $4, expires_at = $5
				WHERE id = $1`,
				sessionID, hashToken(next), hash, now, now.Add(RefreshTokenTTL))
		case bytes.Equal(hash, previous) && now.Sub(refreshedAt) < refreshGrace:
			valid = true // next is the token that replaced this one
		default:
			_, err = tx.Exec(ctx, `UPDATE sessions SET revoked_at = $2 WHERE id = $1`, sessionID, now)
		}
		return err
	})
	if err != nil {
		return Tokens{}, fmt.Errorf("refresh session: %w", err)
	}
	if !valid {
		return Tokens{}, ErrInvalidToken
	}
	return s.tokens(userID, sessionID, next)
}

// Authenticate returns who an access token belongs to. It looks the session up
// each time, so signing out works at once.
func (s *Service) Authenticate(ctx context.Context, accessToken string) (Identity, error) {
	sessionID, err := s.signer.parseAccessToken(accessToken)
	if err != nil {
		return Identity{}, err
	}
	id := Identity{SessionID: sessionID}
	err = s.db.QueryRow(ctx, `
		SELECT device_name, `+userColumns+`
		FROM sessions JOIN users ON users.id = sessions.user_id
		LEFT JOIN pictures ON pictures.user_id = users.id
		WHERE sessions.id = $1 AND revoked_at IS NULL AND expires_at > $2`,
		sessionID, s.now(),
	).Scan(append([]any{&id.Device}, id.User.userFields()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrInvalidToken
	}
	if err != nil {
		return Identity{}, fmt.Errorf("authenticate: %w", err)
	}
	return id, nil
}

// SignedIn says whether a session can still be used.
func (s *Service) SignedIn(ctx context.Context, session uuid.UUID) (ok bool, err error) {
	err = s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sessions WHERE id = $1 AND revoked_at IS NULL AND expires_at > $2)`,
		session, s.now()).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("find session: %w", err)
	}
	return ok, nil
}

// SignOut ends the session a refresh token belongs to. It does nothing if the
// session has already ended.
func (s *Service) SignOut(ctx context.Context, refreshToken string) error {
	sessionID, err := refreshTokenSession(refreshToken)
	if err != nil {
		return nil
	}
	_, err = s.db.Exec(ctx, `
		UPDATE sessions SET revoked_at = $3
		WHERE id = $1 AND $2 IN (refresh_token_hash, previous_refresh_hash) AND revoked_at IS NULL`,
		sessionID, hashToken(refreshToken), s.now())
	if err != nil {
		return fmt.Errorf("sign out: %w", err)
	}
	return nil
}

// SignOutAll ends every session a user has.
func (s *Service) SignOutAll(ctx context.Context, userID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE sessions SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`, userID, s.now())
	if err != nil {
		return fmt.Errorf("sign out everywhere: %w", err)
	}
	return nil
}

// Sessions returns the devices a user is signed in on, last used first.
func (s *Service) Sessions(ctx context.Context, userID uuid.UUID) ([]Session, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, device_name, device_type, created_at, last_used_at, expires_at
		FROM sessions
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2
		ORDER BY last_used_at DESC, id`,
		userID, s.now())
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Session])
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return sessions, nil
}

// EndSession signs one of a user's devices out.
func (s *Service) EndSession(ctx context.Context, userID, sessionID uuid.UUID) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE sessions SET revoked_at = $3
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`,
		sessionID, userID, s.now())
	if err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteExpired removes sessions and login codes that can't be used any more.
func (s *Service) DeleteExpired(ctx context.Context) error {
	now := s.now()
	if _, err := s.db.Exec(ctx, `DELETE FROM login_codes WHERE expires_at <= $1`, now); err != nil {
		return fmt.Errorf("delete expired codes: %w", err)
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1 OR revoked_at IS NOT NULL`, now); err != nil {
		return fmt.Errorf("delete expired sessions: %w", err)
	}
	return nil
}

func (s *Service) tokens(userID, sessionID uuid.UUID, refresh string) (Tokens, error) {
	access, err := s.signer.accessToken(userID, sessionID)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{Access: access, Refresh: refresh}, nil
}

// cleanDeviceName makes a name that came from a device safe to store and show.
func cleanDeviceName(name string, device DeviceType) string {
	name = strings.ToValidUTF8(name, "")
	name = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, name)
	name = strings.TrimSpace(name)
	if name == "" {
		return map[DeviceType]string{Web: "Web browser", Desktop: "Computer", Mobile: "Phone"}[device]
	}
	if runes := []rune(name); len(runes) > maxDeviceName {
		name = string(runes[:maxDeviceName])
	}
	return name
}
