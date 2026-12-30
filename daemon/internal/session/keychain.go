package session

import (
	"errors"

	"github.com/zalando/go-keyring"
)

const keychainService = "renao"

// Keychain keeps the refresh token in the system's password store.
type Keychain struct {
	// Account tells tokens for different servers apart.
	Account string
}

// Load returns the token, or ErrSignedOut if there isn't one.
func (k Keychain) Load() (string, error) {
	token, err := keyring.Get(keychainService, k.Account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrSignedOut
	}
	return token, err
}

// Save replaces the token.
func (k Keychain) Save(token string) error {
	return keyring.Set(keychainService, k.Account, token)
}

// Delete removes the token, if there is one.
func (k Keychain) Delete() error {
	if err := keyring.Delete(keychainService, k.Account); !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}
