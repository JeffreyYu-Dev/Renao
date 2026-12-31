package cloud

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"daemon/internal/chunks"
	"daemon/internal/syncengine"
)

const (
	fetchTimeout  = 5 * time.Minute // for one chunk
	maxFileSize   = 100 << 30
	maxDeviceName = 100 // letters

	// usualSilence is how long GET /events may say nothing. The server shows each minute that
	// it's there. After the computer slept, a dead connection looks like a quiet one.
	usualSilence = 150 * time.Second
)

type wireFile struct {
	ID         string `json:"id"`
	VersionID  string `json:"version_id"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	ContentID  []byte `json:"content_id"`
	ModifiedNS int64  `json:"modified_ns"`
	Executable bool   `json:"executable"`
	Deleted    bool   `json:"deleted"`
	Change     int64  `json:"change"`
	Device     string `json:"device"`
	Branches   []struct {
		ID        string `json:"id"`
		VersionID string `json:"version_id"`
		Device    string `json:"device"`
	} `json:"branches"`
}

// invalid is the error for a reply that can't be right.
func invalid(call, what string) error {
	return fmt.Errorf("%s: %w: %s", call, syncengine.ErrInvalid, what)
}

// ChangesAfter is for syncengine.Server, like the others here.
func (c *Client) ChangesAfter(ctx context.Context, library string, change int64) ([]syncengine.Remote, error) {
	path := "libraries/" + url.PathEscape(library) + "/changes"
	var reply struct {
		Files []wireFile `json:"files"`
	}
	if err := c.long(ctx, http.MethodGet, path+"?after="+strconv.FormatInt(change, 10), nil, &reply); err != nil {
		return nil, err
	}
	files := make([]syncengine.Remote, len(reply.Files))
	last := change
	for i, f := range reply.Files {
		if !plainID(f.ID) || !plainID(f.VersionID) || f.Size < 0 || f.Size > maxFileSize || len(f.ContentID) != len(chunks.Name{}) || f.Change <= last || !plainName(f.Device) {
			return nil, invalid("GET /"+path, "a file can't be right")
		}
		last = f.Change
		files[i] = syncengine.Remote{Change: f.Change, FileID: f.ID, VersionID: f.VersionID, Path: f.Path, Size: f.Size,
			ModifiedNS: f.ModifiedNS, ContentID: chunks.Name(f.ContentID), Executable: f.Executable, Deleted: f.Deleted, Device: f.Device}
		known := map[string]bool{}
		for _, b := range f.Branches {
			if !plainID(b.ID) || b.ID == noID || known[b.ID] || !plainID(b.VersionID) || !plainName(b.Device) {
				return nil, invalid("GET /"+path, "a side branch can't be right")
			}
			known[b.ID] = true
			files[i].Branches = append(files[i].Branches, syncengine.Branch{ID: b.ID, Version: b.VersionID, Device: b.Device})
		}
	}
	return files, nil
}

// plainName says whether a device may have this name. It's shown in a terminal.
func plainName(name string) bool {
	return utf8.RuneCountInString(name) <= maxDeviceName && !strings.ContainsFunc(name, unicode.IsControl)
}

// plainID says whether an id has only letters, digits and -. A version's id is also the name
// of a file while it's downloaded.
func plainID(id string) bool {
	return id != "" && len(id) <= 64 && !strings.ContainsFunc(id, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '-')
	})
}

func (c *Client) Versions(ctx context.Context, library string, versions []string) ([][]chunks.Chunk, error) {
	path := "libraries/" + url.PathEscape(library) + "/versions"
	body := struct {
		Versions []string `json:"versions"`
	}{versions}
	var reply struct {
		Versions [][]wireChunk `json:"versions"`
	}
	if err := c.long(ctx, http.MethodPost, path, body, &reply); err != nil {
		return nil, err
	}
	if len(reply.Versions) != len(versions) {
		return nil, invalid("POST /"+path, fmt.Sprintf("%d lists for %d versions", len(reply.Versions), len(versions)))
	}
	lists := make([][]chunks.Chunk, len(versions))
	for i, list := range reply.Versions {
		lists[i] = make([]chunks.Chunk, len(list))
		for j, chunk := range list {
			if len(chunk.Name) != len(chunks.Name{}) || chunk.Size < 1 || chunk.Size > chunks.MaxSealable {
				return nil, invalid("POST /"+path, "a chunk can't be right")
			}
			lists[i][j] = chunks.Chunk{Name: chunks.Name(chunk.Name), Size: chunk.Size}
		}
	}
	return lists, nil
}

func (c *Client) Downloads(ctx context.Context, library string, names []chunks.Name) ([]syncengine.Link, error) {
	path := "libraries/" + url.PathEscape(library) + "/links"
	body := struct {
		Chunks [][]byte `json:"chunks"`
	}{make([][]byte, len(names))}
	for i := range names {
		body.Chunks[i] = names[i][:]
	}
	return c.links(ctx, path, body, len(names))
}

// links asks for n links.
func (c *Client) links(ctx context.Context, path string, body any, n int) ([]syncengine.Link, error) {
	var reply struct {
		Links []struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"links"`
	}
	if err := c.long(ctx, http.MethodPost, path, body, &reply); err != nil {
		return nil, err
	}
	if len(reply.Links) != n {
		return nil, invalid("POST /"+path, fmt.Sprintf("%d links for %d chunks", len(reply.Links), n))
	}
	links := make([]syncengine.Link, n)
	for i, link := range reply.Links {
		links[i] = syncengine.Link{URL: link.URL, Headers: link.Headers}
	}
	return links, nil
}

// Fetch gets a sealed chunk of up to most bytes. As with Send, its errors never have the
// link or anything the bucket says.
func (c *Client) Fetch(ctx context.Context, link syncengine.Link, most int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return nil, errors.New("get a chunk: the link can't be read")
	}
	for name, value := range link.Headers {
		req.Header.Set(name, value)
	}
	resp, err := c.sender.http.Do(req)
	if err != nil {
		if withLink, ok := errors.AsType[*url.Error](err); ok {
			err = withLink.Err
		}
		return nil, fmt.Errorf("get a chunk: %w", err)
	}
	defer resp.Body.Close()
	switch status := resp.StatusCode; {
	case status == http.StatusOK:
	case status == http.StatusForbidden:
		return nil, syncengine.ErrLinkEnded
	case status == http.StatusTooManyRequests, status == http.StatusRequestTimeout, status >= 500:
		return nil, fmt.Errorf("get a chunk: the bucket says %d", status)
	default:
		return nil, fmt.Errorf("%w: it says %d", syncengine.ErrRefused, status)
	}
	if resp.ContentLength > int64(most) {
		return nil, fmt.Errorf("%w: it's too large", syncengine.ErrRefused)
	}
	sealed := make([]byte, 0, max(resp.ContentLength, 512)+1)
	for {
		n, err := resp.Body.Read(sealed[len(sealed):cap(sealed)])
		if sealed = sealed[:len(sealed)+n]; len(sealed) > most {
			return nil, fmt.Errorf("%w: it's too large", syncengine.ErrRefused)
		}
		if errors.Is(err, io.EOF) {
			return sealed, nil
		}
		if err != nil {
			return nil, fmt.Errorf("get a chunk: %w", err)
		}
		if len(sealed) == cap(sealed) {
			sealed = append(sealed, 0)[:len(sealed)]
		}
	}
}

// Listen tells news which library is at which number, first for all of them. It always ends
// with an error: ctx's, or why the connection broke.
func (c *Client) Listen(ctx context.Context, libraries []string, news func(library string, change int64)) error {
	for again := false; ; again = true {
		token, err := c.tokens.AccessToken(ctx)
		if err != nil {
			return fmt.Errorf("GET /events: get a token: %w", err)
		}
		if err = c.listen(ctx, token, libraries, news); again || !errors.Is(err, ErrSignedOut) {
			return fmt.Errorf("GET /events: %w", err)
		}
		c.tokens.Forget(token)
	}
}

func (c *Client) listen(ctx context.Context, token string, libraries []string, news func(library string, change int64)) error {
	quiet, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := time.AfterFunc(c.silence, func() { cancel(errors.New("the server is silent")) })
	defer silent.Stop()

	address := c.server.JoinPath("events")
	address.RawQuery = url.Values{"library": libraries}.Encode()
	req, err := http.NewRequestWithContext(quiet, http.MethodGet, address.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.Join(ctx.Err(), context.Cause(quiet), err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return ErrSignedOut
	default:
		return errors.New(resp.Status)
	}
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, 4<<10)
	for lines.Scan() {
		silent.Reset(c.silence)
		if len(lines.Bytes()) == 0 {
			continue // a sign of life
		}
		var one struct {
			Library string `json:"library"`
			Change  int64  `json:"change"`
		}
		if json.Unmarshal(lines.Bytes(), &one) != nil || one.Change < 0 {
			return errors.New("the news can't be read")
		}
		news(one.Library, one.Change)
	}
	if err := errors.Join(ctx.Err(), context.Cause(quiet), lines.Err()); err != nil {
		return err
	}
	return errors.New("the server ended it")
}
