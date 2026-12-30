package session

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/oauth2"
)

// Why SignIn didn't finish, when it's up to the person.
var (
	ErrCancelled        = errors.New("sign-in was cancelled")
	ErrEmailNotVerified = errors.New("verify your email first")
	ErrTimedOut         = errors.New("sign-in took too long")
)

// SignIn signs this computer in through the browser. open shows the person a
// URL. The server sends the browser back to a port that only this computer can
// reach, with a code that only this Client can use.
func (c *Client) SignIn(ctx context.Context, provider string, open func(url string) error) error {
	ctx, cancel := context.WithTimeout(ctx, c.loginTimeout)
	defer cancel()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("wait for browser: %w", err)
	}
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	answers := make(chan url.Values, 1)
	srv := &http.Server{Handler: callback(state, answers), ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(listener)
	defer func() {
		// Shutdown rather than Close, so the browser gets its page.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}()

	login := c.server.JoinPath("auth", provider)
	login.RawQuery = url.Values{
		"client":         {"desktop"},
		"redirect_uri":   {"http://" + listener.Addr().String() + "/callback"},
		"state":          {state},
		"code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)},
	}.Encode()
	if err := open(login.String()); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}

	var answer url.Values
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ErrTimedOut
		}
		return fmt.Errorf("wait for browser: %w", ctx.Err())
	case answer = <-answers:
	}
	switch reason := answer.Get("error"); reason {
	case "":
	case "access_denied":
		return ErrCancelled
	case "unverified_email":
		return fmt.Errorf("%s: %w", provider, ErrEmailNotVerified)
	default:
		return fmt.Errorf("sign-in failed: %q", reason)
	}

	t, err := c.redeem(ctx, answer.Get("code"), verifier)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	previous, loadErr := c.store.Load()
	if err := c.keep(t); err != nil {
		// Nothing here can use the new session, so don't leave it open.
		return errors.Join(err, c.endOnServer(ctx, t.Refresh))
	}
	if loadErr == nil {
		// The session this one replaces would only clutter the device list. It
		// expires by itself if this fails.
		_ = c.endOnServer(ctx, previous)
	}
	return nil
}

// callback receives the browser. Requests without the right state aren't from
// the server, and are ignored.
func callback(state string, answers chan<- url.Values) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "This sign-in link isn't valid.", http.StatusBadRequest)
			return
		}
		select {
		case answers <- q:
		default: // already answered
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, "You can close this tab and go back to Renao.\n")
	})
	return mux
}
