package cloud

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/time/rate"

	"daemon/internal/syncengine"
)

const (
	sendTimeout = 5 * time.Minute // for one chunk
	sendAtOnce  = 64 << 10        // bytes between two looks at the speed limit
	mostSenders = 16              // that may share the speed limit
)

// sender puts chunks in the bucket.
type sender struct {
	http  *http.Client
	limit *rate.Limiter
}

// newSender returns a sender without a limit.
func newSender() *sender {
	return &sender{limit: rate.NewLimiter(rate.Inf, sendAtOnce), http: &http.Client{
		// A link is for one address. Following a redirect would show it to another.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// LimitUploads also counts for what's being sent right now.
func (c *Client) LimitUploads(bytes int64) {
	limit := rate.Limit(bytes)
	if bytes == 0 {
		limit = rate.Inf
	}
	c.sender.limit.SetLimit(limit)
}

// Send puts a sealed chunk where the link says. It's fine if it's there already. Its errors
// never have the link or anything the bucket says, because whoever has a link can use it.
func (c *Client) Send(ctx context.Context, link syncengine.Link, sealed []byte) error {
	timeout := sendTimeout
	// Nothing with rate.Inf, which is the largest number there is.
	timeout += time.Duration(float64(mostSenders*len(sealed)) / float64(c.sender.limit.Limit()) * float64(time.Second))
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	body := func() io.ReadCloser {
		return io.NopCloser(&limited{ctx: ctx, limit: c.sender.limit, r: bytes.NewReader(sealed)})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, link.URL, body())
	if err != nil {
		return errors.New("send a chunk: the link can't be read")
	}
	req.ContentLength = int64(len(sealed))
	req.GetBody = func() (io.ReadCloser, error) { return body(), nil }
	for name, value := range link.Headers {
		req.Header.Set(name, value)
	}
	resp, err := c.sender.http.Do(req)
	if err != nil {
		if withLink, ok := errors.AsType[*url.Error](err); ok {
			err = withLink.Err
		}
		return fmt.Errorf("send a chunk: %w", err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // so that the connection can be used again
	resp.Body.Close()
	switch status := resp.StatusCode; {
	case status == http.StatusOK, status == http.StatusPreconditionFailed: // it was there already
		return nil
	case status == http.StatusForbidden:
		return syncengine.ErrLinkEnded
	case status == http.StatusTooManyRequests, status == http.StatusRequestTimeout, status >= 500:
		return fmt.Errorf("send a chunk: the bucket says %d", status)
	default:
		return fmt.Errorf("%w: it says %d", syncengine.ErrRefused, status)
	}
}

// limited reads no faster than the limit.
type limited struct {
	ctx   context.Context
	limit *rate.Limiter
	r     io.Reader
}

func (l *limited) Read(p []byte) (int, error) {
	n, err := l.r.Read(p[:min(len(p), sendAtOnce)])
	if n > 0 {
		if err := l.limit.WaitN(l.ctx, n); err != nil {
			return 0, err
		}
	}
	return n, err
}
