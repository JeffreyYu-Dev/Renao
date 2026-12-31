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
	"time"
)

const (
	requestTimeout = 15 * time.Second
	maxReply       = 1 << 20
)

var (
	// ErrSignedOut means the server doesn't accept the access token.
	ErrSignedOut = errors.New("the server says nobody is signed in")
	// ErrNotFound means there's no such library, or that it's somebody else's.
	ErrNotFound = errors.New("the server doesn't have it")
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
}

// New returns a Client for the server at the given URL.
func New(server *url.URL, tokens Tokens) *Client {
	return &Client{server: server, tokens: tokens, http: &http.Client{Timeout: requestTimeout}}
}

// Libraries returns those of whoever is signed in.
func (c *Client) Libraries(ctx context.Context) ([]Library, error) {
	var reply struct {
		Libraries []Library `json:"libraries"`
	}
	err := c.call(ctx, http.MethodGet, "libraries", nil, &reply)
	return reply.Libraries, err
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

// call sends in as JSON, if there's any, and reads the reply into out. Its errors
// never have anything from the reply, because that can be a key.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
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
		err = c.send(ctx, method, path, token, body, out)
		if again || !errors.Is(err, ErrSignedOut) {
			return err
		}
		// Maybe only the token has ended. A new one settles it.
		c.tokens.Forget(token)
	}
}

// send is one try of call. Without a body it's nil.
func (c *Client) send(ctx context.Context, method, path, token string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.server.JoinPath(path).String(), bytes.NewReader(body))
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
	case resp.StatusCode != http.StatusOK:
		err = errors.New(resp.Status)
	case json.NewDecoder(io.LimitReader(resp.Body, maxReply)).Decode(out) != nil:
		err = errors.New("the reply can't be read")
	}
	if err != nil {
		return fmt.Errorf("%s /%s: %w", method, path, err)
	}
	return nil
}
