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
	AvatarURL string    `json:"avatar_url"` // empty without a picture
	// OwnPicture is true once they've chosen or removed a picture themselves.
	OwnPicture bool `json:"own_picture"`
	// PictureID is the picture they chose, which this server has. AvatarURL is
	// empty until whoever knows the server's address fills it in.
	PictureID *uuid.UUID `json:"-"`
	CreatedAt time.Time  `json:"created_at"`
}

// userColumns and userFields go together in a query on users and their pictures.
const userColumns = `users.id, users.name, users.email, users.avatar_url, users.own_picture, pictures.id, users.created_at`

func (u *User) userFields() []any {
	return []any{&u.ID, &u.Name, &u.Email, &u.AvatarURL, &u.OwnPicture, &u.PictureID, &u.CreatedAt}
}

// User returns the user with the given id.
func (s *Service) User(ctx context.Context, id uuid.UUID) (User, error) {
	var u User
	err := s.db.QueryRow(ctx, `
		SELECT `+userColumns+`
		FROM users LEFT JOIN pictures ON pictures.user_id = users.id
		WHERE users.id = $1`, id).Scan(u.userFields()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return u, nil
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
			UPDATE users SET
				name = CASE WHEN own_name THEN name ELSE $3 END,
				avatar_url = CASE WHEN own_picture THEN avatar_url ELSE $4 END,
				updated_at = $5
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
