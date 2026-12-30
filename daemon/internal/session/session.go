// Package session keeps this computer signed in to the server.
package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

const (
	requestTimeout = 15 * time.Second
	// refreshEarly is how long before it expires an access token is replaced.
	refreshEarly = time.Minute
)

// ErrSignedOut means this computer isn't signed in, or its session was ended.
var ErrSignedOut = errors.New("not signed in")

// ErrServerNotTold means this computer is signed out, but the server still has
// the session.
var ErrServerNotTold = errors.New("signed out here, but the server still has the session")

// Store keeps the refresh token between runs. Load returns ErrSignedOut if there
// is no token.
type Store interface {
	Load() (string, error)
	Save(token string) error
	Delete() error
}

// User is the signed-in person.
type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	// Picture is the address of their picture, or empty without one.
	Picture string `json:"avatar_url"`
	// OwnPicture is true once they've chosen or removed a picture themselves.
	OwnPicture bool `json:"own_picture"`
}

// Client is this computer's session. It is safe for concurrent use.
type Client struct {
	server *url.URL
	store  Store
	http   *http.Client
	// loginTimeout is how long SignIn waits for the browser.
	loginTimeout time.Duration

	mu      sync.Mutex
	access  string
	expires time.Time
}

// New returns a Client for the server at the given URL.
func New(server *url.URL, store Store) *Client {
	return &Client{
		server:       server,
		store:        store,
		http:         &http.Client{Timeout: requestTimeout},
		loginTimeout: 5 * time.Minute,
	}
}

type tokens struct {
	Access    string `json:"access_token"`
	ExpiresIn int    `json:"expires_in"` // seconds
	Refresh   string `json:"refresh_token"`
}

// AccessToken returns a token for calling the server, and refreshes it first if
// it's about to expire.
func (c *Client) AccessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access != "" && time.Until(c.expires) > refreshEarly {
		return c.access, nil
	}

	refresh, err := c.store.Load()
	if err != nil {
		return "", err
	}
	t, err := c.refresh(ctx, refresh)
	if errors.Is(err, ErrSignedOut) {
		// Another daemon process may have refreshed since the token was read.
		latest, loadErr := c.store.Load()
		if loadErr != nil {
			return "", loadErr
		}
		if latest == refresh {
			c.access = ""
			return "", errors.Join(ErrSignedOut, c.store.Delete())
		}
		t, err = c.refresh(ctx, latest)
	}
	if err != nil {
		return "", err
	}
	if err := c.keep(t); err != nil {
		return "", err
	}
	return c.access, nil
}

// Me returns the signed-in person.
func (c *Client) Me(ctx context.Context) (User, error) {
	var user User
	if err := c.callSignedIn(ctx, http.MethodGet, "/me", nil, &user); err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return user, nil
}

// callSignedIn is call with an access token.
func (c *Client) callSignedIn(ctx context.Context, method, path string, in, out any) error {
	token, err := c.AccessToken(ctx)
	if err != nil {
		return err
	}
	err = c.call(ctx, method, path, token, in, out)
	if errors.Is(err, ErrSignedOut) {
		// Maybe only the access token has ended. A new one settles it.
		c.forget(token)
		if token, err = c.AccessToken(ctx); err != nil {
			return err
		}
		err = c.call(ctx, method, path, token, in, out)
	}
	return err
}

// forget makes the next AccessToken get a new one, if access is still in use.
func (c *Client) forget(access string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access == access {
		c.access = ""
	}
}

// SignOut ends the session, here and on the server. If the server can't be
// reached it still forgets the session here, and returns ErrServerNotTold.
func (c *Client) SignOut(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	refresh, err := c.store.Load()
	if err != nil {
		return err
	}
	serverErr := c.endOnServer(ctx, refresh)
	c.access = ""
	if err := c.store.Delete(); err != nil {
		return fmt.Errorf("forget session: %w", err)
	}
	if serverErr != nil {
		return fmt.Errorf("%w: %w", ErrServerNotTold, serverErr)
	}
	return nil
}

// refresh swaps the refresh token for new tokens. It goes on if ctx ends, because
// the old token stops working even if nobody gets the new one.
func (c *Client) refresh(ctx context.Context, token string) (tokens, error) {
	ctx = context.WithoutCancel(ctx)
	var t tokens
	if err := c.call(ctx, http.MethodPost, "/auth/refresh", "", map[string]string{"refresh_token": token}, &t); err != nil {
		return tokens{}, fmt.Errorf("refresh session: %w", err)
	}
	return t, nil
}

func (c *Client) redeem(ctx context.Context, code, verifier string) (tokens, error) {
	name, err := os.Hostname()
	if err != nil {
		name = "" // the server has a default
	}
	var t tokens
	err = c.call(ctx, http.MethodPost, "/auth/token", "", map[string]string{
		"code": code, "code_verifier": verifier, "device_name": name,
	}, &t)
	if err != nil {
		return tokens{}, fmt.Errorf("finish sign-in: %w", err)
	}
	return t, nil
}

func (c *Client) endOnServer(ctx context.Context, token string) error {
	return c.call(ctx, http.MethodPost, "/auth/logout", "", map[string]string{"refresh_token": token}, nil)
}

// keep stores new tokens. The caller holds c.mu.
func (c *Client) keep(t tokens) error {
	if err := c.store.Save(t.Refresh); err != nil {
		return fmt.Errorf("save session: %w", err)
	}
	c.access = t.Access
	// Round drops the running time, which can stop while the computer sleeps.
	c.expires = time.Now().Round(0).Add(time.Duration(t.ExpiresIn) * time.Second)
	return nil
}

// call sends in as JSON, or as it is if it's bytes, and reads the reply into out.
// Either may be nil. A 401 becomes ErrSignedOut.
func (c *Client) call(ctx context.Context, method, path, bearer string, in, out any) error {
	var body io.Reader
	contentType := "application/json"
	switch in := in.(type) {
	case nil:
	case []byte:
		contentType = "application/octet-stream"
		body = bytes.NewReader(in)
	default:
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server.JoinPath(path).String(), body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrSignedOut
	case resp.StatusCode >= 300:
		return fmt.Errorf("%s %s: %s", method, path, resp.Status)
	case out == nil:
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
