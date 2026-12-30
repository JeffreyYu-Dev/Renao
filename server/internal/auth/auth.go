// Package auth signs people in with GitHub or Google and keeps one session for
// each of their devices.
package auth

import (
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// AccessTokenTTL is how long a device can go before it has to refresh.
	AccessTokenTTL = 15 * time.Minute
	// RefreshTokenTTL is how long a device stays signed in without being used.
	RefreshTokenTTL = 30 * 24 * time.Hour

	// refreshGrace is how long a replaced refresh token still works. It covers
	// two browser tabs that refresh together, and replies that get lost.
	refreshGrace = 30 * time.Second
	loginCodeTTL = time.Minute
)

var (
	// ErrInvalidToken means a token or code is wrong, expired or already used,
	// or that its session has ended.
	ErrInvalidToken = errors.New("invalid or expired token")
	// ErrUnverifiedEmail means the provider hasn't verified the account's email.
	ErrUnverifiedEmail = errors.New("the account has no verified email")
	// ErrNotFound means the user has no such session.
	ErrNotFound = errors.New("not found")
)

// DeviceType is the kind of app a session belongs to.
type DeviceType string

const (
	Web     DeviceType = "web"
	Desktop DeviceType = "desktop"
	Mobile  DeviceType = "mobile"
)

// Service manages users and sessions. It is safe for concurrent use.
type Service struct {
	db     *pgxpool.Pool
	signer *Signer
	now    func() time.Time
}

// NewService returns a Service that stores its data in db.
func NewService(db *pgxpool.Pool, signer *Signer) *Service {
	return &Service{db: db, signer: signer, now: time.Now}
}
