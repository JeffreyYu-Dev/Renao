package auth

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
)

// User is a person with an account.
type User struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	AvatarURL string    `json:"avatar_url"`
	CreatedAt time.Time `json:"created_at"`
}

// Profile is what a provider says about the person who signed in.
type Profile struct {
	Provider  string
	ID        string // the provider's id for the account, which never changes
	Name      string
	Email     string // empty unless the provider has verified it
	AvatarURL string
}

// SignIn returns the user that profile belongs to, and creates one the first
// time. Accounts from different providers with the same email are one user. That
// is only safe because the providers have verified the email.
func (s *Service) SignIn(ctx context.Context, profile Profile) (uuid.UUID, error) {
	if profile.Email == "" {
		return uuid.UUID{}, ErrUnverifiedEmail
	}

	var userID uuid.UUID
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			UPDATE users SET name = $3, avatar_url = $4, updated_at = $5
			FROM identities
			WHERE identities.user_id = users.id AND provider = $1 AND provider_user_id = $2
			RETURNING users.id`,
			profile.Provider, profile.ID, profile.Name, profile.AvatarURL, s.now(),
		).Scan(&userID)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// The update changes nothing, but makes RETURNING work for a user who
		// already exists.
		if err := tx.QueryRow(ctx, `
			INSERT INTO users (name, email, avatar_url) VALUES ($1, lower($2), $3)
			ON CONFLICT (email) DO UPDATE SET email = excluded.email
			RETURNING id`,
			profile.Name, profile.Email, profile.AvatarURL,
		).Scan(&userID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO identities (provider, provider_user_id, user_id) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`,
			profile.Provider, profile.ID, userID)
		return err
	})
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("sign in: %w", err)
	}
	return userID, nil
}
