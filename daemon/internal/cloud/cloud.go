// Package cloud is the daemon's way to the server for everything about syncing.
package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"daemon/internal/syncengine"
)

// limits are how long a request may take, and how large its reply can be.
type limits struct {
	timeout time.Duration
	reply   int64
}

var (
	usual = limits{15 * time.Second, 1 << 20}
	// A large file is a long list of chunks. The server has 2 minutes for that.
	large = limits{150 * time.Second, 8 << 20}
)

var (
	// ErrSignedOut means the server doesn't accept the access token.
	ErrSignedOut = errors.New("the server says nobody is signed in")
	// ErrNotFound means there's no such library, or that it's somebody else's.
	ErrNotFound = syncengine.ErrNotThere
	// ErrSomebodyElse means that who is signed in isn't who a library was made for.
	ErrSomebodyElse = errors.New("somebody else is signed in")
)

// Tokens gives out access tokens. session.Account does.
type Tokens interface {
	AccessToken(ctx context.Context) (string, error)
	// Forget says that the server refused token, so that the next one is new.
	Forget(token string)
}

// Library is a folder that syncs, on any computer.
type Library struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Client calls the server. It is safe for concurrent use.
type Client struct {
	server *url.URL
	tokens Tokens
	http   *http.Client
	sender *sender

	silence time.Duration // see usualSilence
}

// New returns a Client for the server at the given URL.
func New(server *url.URL, tokens Tokens) *Client {
	return &Client{server: server, tokens: tokens, http: &http.Client{}, sender: newSender(), silence: usualSilence}
}

// Libraries returns those of whoever is signed in.
func (c *Client) Libraries(ctx context.Context) ([]Library, error) {
	var reply struct {
		Libraries []Library `json:"libraries"`
	}
	err := c.call(ctx, http.MethodGet, "libraries", nil, &reply)
	return reply.Libraries, err
}

// Storage returns how many bytes whoever is signed in uses on the server, old versions included, and how many
// they may.
func (c *Client) Storage(ctx context.Context) (used, limit int64, err error) {
	var reply struct {
		Used  int64 `json:"used_bytes"`
		Limit int64 `json:"limit_bytes"`
	}
	if err := c.call(ctx, http.MethodGet, "me/storage", nil, &reply); err != nil {
		return 0, 0, err
	}
	if reply.Used < 0 || reply.Limit < 1 {
		return 0, 0, invalid("GET /me/storage", "that can't be right")
	}
	return reply.Used, reply.Limit, nil
}

// MakeLibrary makes a library for user. It's safe to try again.
func (c *Client) MakeLibrary(ctx context.Context, user string, library Library) error {
	var made Library
	return c.call(ctx, http.MethodPost, "libraries", map[string]string{
		"id": library.ID, "user_id": user, "name": library.Name,
	}, &made)
}

// LibraryKey returns the key that a library's other keys are made from.
func (c *Client) LibraryKey(ctx context.Context, library string) ([]byte, error) {
	var reply struct {
		Key []byte `json:"key"`
	}
	err := c.call(ctx, http.MethodGet, "libraries/"+url.PathEscape(library)+"/key", nil, &reply)
	return reply.Key, err
}

// call sends in as JSON, if there's any, and reads the reply into out, unless that's nil. Its errors
// never have anything from the reply, because that can be a key.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	return c.callWith(ctx, usual, method, path, in, out)
}

// long is call for what can be large.
func (c *Client) long(ctx context.Context, method, path string, in, out any) error {
	return c.callWith(ctx, large, method, path, in, out)
}

func (c *Client) callWith(ctx context.Context, most limits, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for again := false; ; again = true {
		token, err := c.tokens.AccessToken(ctx)
		if err != nil {
			return fmt.Errorf("%s /%s: get a token: %w", method, path, err)
		}
		err = c.try(ctx, most, method, path, token, body, out)
		if again || !errors.Is(err, ErrSignedOut) {
			return err
		}
		// Maybe only the token has ended. A new one settles it.
		c.tokens.Forget(token)
	}
}

// try is one try of call. Without a body it's nil.
func (c *Client) try(ctx context.Context, most limits, method, path, token string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, most.timeout)
	defer cancel()
	path, query, _ := strings.Cut(path, "?")
	address := c.server.JoinPath(path)
	address.RawQuery = query
	req, err := http.NewRequestWithContext(ctx, method, address.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		err = ErrSignedOut
	case resp.StatusCode == http.StatusNotFound:
		err = ErrNotFound
	case resp.StatusCode == http.StatusConflict:
		err = ErrSomebodyElse
	case resp.StatusCode == http.StatusBadRequest, resp.StatusCode == http.StatusRequestEntityTooLarge:
		err = syncengine.ErrInvalid
	case resp.StatusCode == http.StatusInsufficientStorage:
		var reply struct {
			Missing int64 `json:"missing_bytes"`
		}
		json.NewDecoder(io.LimitReader(resp.Body, most.reply)).Decode(&reply) // it's full either way
		err = fmt.Errorf("%w: %d bytes are missing", syncengine.ErrStorageFull, reply.Missing)
	case resp.StatusCode == http.StatusNoContent && out == nil:
	case resp.StatusCode != http.StatusOK:
		err = errors.New(resp.Status)
	case json.NewDecoder(io.LimitReader(resp.Body, most.reply)).Decode(out) != nil:
		err = errors.New("the reply can't be read")
	}
	if err != nil {
		return fmt.Errorf("%s /%s: %w", method, path, err)
	}
	return nil
}
