package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// maxPicture is the most bytes a picture can have. It has to fit in a gRPC
// message, which can be 4 MB.
const maxPicture = 3 << 20

// SetName changes the signed-in person's name on the server.
func (a *Account) SetName(ctx context.Context, name string) error {
	return a.changeUser(ctx, http.MethodPatch, "/me", map[string]string{"name": name})
}

// SetPicture changes the signed-in person's picture on the server. An empty one
// removes it.
func (a *Account) SetPicture(ctx context.Context, picture []byte) error {
	if len(picture) == 0 {
		return a.changeUser(ctx, http.MethodDelete, "/me/picture", nil)
	}
	return a.changeUser(ctx, http.MethodPut, "/me/picture", picture)
}

// changeUser sends a change to the server, which replies with the changed user.
func (a *Account) changeUser(ctx context.Context, method, path string, in any) error {
	var user User
	if err := a.client.callSignedIn(ctx, method, path, in, &user); err != nil {
		return fmt.Errorf("change user: %w", err)
	}
	a.update(func() {
		// Somebody else may have signed in meanwhile.
		if a.session.User.ID == user.ID {
			a.session.User = user
		}
	})
	return nil
}

// Picture returns the signed-in person's picture, or nothing if they have none.
func (a *Account) Picture(ctx context.Context) ([]byte, error) {
	a.mu.Lock()
	address := a.session.User.Picture
	a.mu.Unlock()
	if address == "" {
		return nil, nil
	}
	picture, err := a.client.download(ctx, address)
	if err != nil {
		return nil, fmt.Errorf("get picture: %w", err)
	}
	return picture, nil
}

// download gets a public file. It never sends a token, because providers have
// their own servers for pictures.
func (c *Client) download(ctx context.Context, address string) ([]byte, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" && (u.Scheme != c.server.Scheme || u.Host != c.server.Host) {
		return nil, errors.New("the address isn't https")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxPicture+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxPicture {
		return nil, errors.New("too big")
	}
	return b, nil
}
