package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // the kinds of picture that DecodeConfig knows
	_ "image/png"
	"strings"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
)

const (
	// MaxPictureSize is the most bytes a picture can have.
	MaxPictureSize = 1 << 20
	// maxPictureSide is the most pixels it can have across or down.
	maxPictureSide = 1024
	maxNameLength  = 100
)

var (
	// ErrInvalidName means a name is empty, too long or has control characters.
	ErrInvalidName = errors.New("invalid name")
	// ErrInvalidPicture means a picture is too big, or isn't PNG or JPEG.
	ErrInvalidPicture = errors.New("invalid picture")
)

// Picture is a picture that somebody chose.
type Picture struct {
	Type  string // its media type
	Image []byte
}

// SetName changes a user's name. Signing in no longer replaces it with the
// provider's.
func (s *Service) SetName(ctx context.Context, userID uuid.UUID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return ErrInvalidName
	}
	_, err := s.db.Exec(ctx, `UPDATE users SET name = $2, own_name = true, updated_at = $3 WHERE id = $1`,
		userID, name, s.now())
	if err != nil {
		return fmt.Errorf("set name: %w", err)
	}
	return nil
}

// SetPicture changes a user's picture. Signing in no longer replaces it with the
// provider's.
func (s *Service) SetPicture(ctx context.Context, userID uuid.UUID, picture []byte) error {
	config, format, err := image.DecodeConfig(bytes.NewReader(picture))
	if err != nil || len(picture) > MaxPictureSize || max(config.Width, config.Height) > maxPictureSide {
		return ErrInvalidPicture
	}
	return s.changePicture(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO pictures (user_id, type, image) VALUES ($1, $2, $3)
			ON CONFLICT (user_id) DO UPDATE
			SET id = excluded.id, type = excluded.type, image = excluded.image, created_at = excluded.created_at`,
			userID, "image/"+format, picture)
		return err
	})
}

// RemovePicture leaves a user without a picture, even if the provider has one.
func (s *Service) RemovePicture(ctx context.Context, userID uuid.UUID) error {
	return s.changePicture(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM pictures WHERE user_id = $1`, userID)
		return err
	})
}

func (s *Service) changePicture(ctx context.Context, userID uuid.UUID, change func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// This also makes two changes at once take turns.
		if _, err := tx.Exec(ctx, `UPDATE users SET avatar_url = '', own_picture = true, updated_at = $2 WHERE id = $1`,
			userID, s.now()); err != nil {
			return err
		}
		return change(tx)
	})
	if err != nil {
		return fmt.Errorf("change picture: %w", err)
	}
	return nil
}

// Picture returns the picture with the given id, or ErrNotFound.
func (s *Service) Picture(ctx context.Context, id uuid.UUID) (Picture, error) {
	var p Picture
	err := s.db.QueryRow(ctx, `SELECT type, image FROM pictures WHERE id = $1`, id).Scan(&p.Type, &p.Image)
	if errors.Is(err, pgx.ErrNoRows) {
		return Picture{}, ErrNotFound
	}
	if err != nil {
		return Picture{}, fmt.Errorf("get picture: %w", err)
	}
	return p, nil
}
