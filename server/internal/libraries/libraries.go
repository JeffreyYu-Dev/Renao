// Package libraries keeps the folders that people sync, and knows who may use them.
package libraries

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"server/internal/keys"
)

const (
	maxNameLength = 255 // as long as a folder's name can be

	// MayUse is who may use a library. Every query for a person has it, with them as $1.
	// Whatever else belongs to a library is joined with it.
	MayUse = `libraries.owner_id = $1`

	// columns and fields go together in a query.
	columns = `libraries.id, libraries.name, libraries.created_at`
)

var (
	// ErrNotFound means there's no such library, or that it's somebody else's.
	ErrNotFound = errors.New("library not found")
	// ErrInvalidName means a name is empty, too long or has control characters.
	ErrInvalidName = errors.New("invalid library name")
	// ErrInvalidID means a new library has no id.
	ErrInvalidID = errors.New("invalid library id")
)

// Library is a folder that syncs.
type Library struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func (l *Library) fields() []any { return []any{&l.ID, &l.Name, &l.CreatedAt} }

// Service manages libraries. It is safe for concurrent use.
type Service struct {
	db      *pgxpool.Pool
	wrapper keys.Wrapper
}

// NewService returns a Service that stores libraries in db, and protects their keys
// with wrapper.
func NewService(db *pgxpool.Pool, wrapper keys.Wrapper) *Service {
	return &Service{db: db, wrapper: wrapper}
}

// List returns the libraries that user may use, by name.
func (s *Service) List(ctx context.Context, user uuid.UUID) ([]Library, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+columns+` FROM libraries WHERE `+MayUse+`
		ORDER BY lower(name), created_at, id`, user)
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	list, err := pgx.AppendRows([]Library{}, rows, func(row pgx.CollectableRow) (Library, error) {
		var library Library
		return library, row.Scan(library.fields()...)
	})
	if err != nil {
		return nil, fmt.Errorf("list libraries: %w", err)
	}
	return list, nil
}

// Make makes a library with a new key. If user already has one with this id, it
// returns that as it is, so it's safe to try again.
func (s *Service) Make(ctx context.Context, user, id uuid.UUID, name string) (Library, error) {
	name, err := cleanName(name)
	if err != nil {
		return Library{}, err
	}
	if id == uuid.Nil() {
		return Library{}, ErrInvalidID
	}
	wrapped, err := s.wrapper.Wrap(ctx, id, keys.New())
	if err != nil {
		return Library{}, fmt.Errorf("wrap the key of library %s: %w", id, err)
	}
	if _, err := s.db.Exec(ctx, `
		INSERT INTO libraries (id, owner_id, name, wrapped_key) VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO NOTHING`, id, user, name, wrapped); err != nil {
		return Library{}, fmt.Errorf("make library: %w", err)
	}
	var library Library
	err = s.get(ctx, `SELECT `+columns+` FROM libraries WHERE `+MayUse+` AND id = $2`, []any{user, id}, library.fields()...)
	return library, err
}

// Rename changes a library's name. The folders keep theirs.
func (s *Service) Rename(ctx context.Context, user, id uuid.UUID, name string) (Library, error) {
	name, err := cleanName(name)
	if err != nil {
		return Library{}, err
	}
	var library Library
	err = s.get(ctx, `UPDATE libraries SET name = $3 WHERE `+MayUse+` AND id = $2 RETURNING `+columns,
		[]any{user, id, name}, library.fields()...)
	return library, err
}

// Key returns the key that a library's files are encrypted with. Never log it.
func (s *Service) Key(ctx context.Context, user, id uuid.UUID) ([]byte, error) {
	var wrapped []byte
	if err := s.get(ctx, `SELECT wrapped_key FROM libraries WHERE `+MayUse+` AND id = $2`, []any{user, id}, &wrapped); err != nil {
		return nil, err
	}
	return s.unwrap(ctx, id, wrapped)
}

// CheckMasterKey returns an error if the newest key doesn't open, as with another
// master key than before. New keys mustn't be wrapped with that.
func (s *Service) CheckMasterKey(ctx context.Context) error {
	var (
		id      uuid.UUID
		wrapped []byte
	)
	err := s.get(ctx, `SELECT id, wrapped_key FROM libraries ORDER BY created_at DESC, id LIMIT 1`, nil, &id, &wrapped)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.unwrap(ctx, id, wrapped)
	return err
}

func (s *Service) unwrap(ctx context.Context, id uuid.UUID, wrapped []byte) ([]byte, error) {
	key, err := s.wrapper.Unwrap(ctx, id, wrapped)
	if err != nil {
		return nil, fmt.Errorf("unwrap the key of library %s: %w", id, err)
	}
	return key, nil
}

// get reads one row, or returns ErrNotFound.
func (s *Service) get(ctx context.Context, query string, args []any, into ...any) error {
	err := s.db.QueryRow(ctx, query, args...).Scan(into...)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("get library: %w", err)
	}
	return nil
}

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return "", ErrInvalidName
	}
	return name, nil
}
