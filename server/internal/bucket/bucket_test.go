package bucket

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// newBucket returns the bucket in TEST_BUCKET_URL. These tests also show whether another
// bucket can be used: all of them have to pass on it.
func newBucket(t *testing.T) *Bucket {
	t.Helper()
	address := os.Getenv("TEST_BUCKET_URL")
	if address == "" {
		t.Skip("TEST_BUCKET_URL is not set")
	}
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return New(Settings{
		URL: u, PublicURL: u,
		Region: cmp.Or(os.Getenv("TEST_BUCKET_REGION"), "auto"),
		Name:   cmp.Or(os.Getenv("TEST_BUCKET_NAME"), "renao"),
		Key:    cmp.Or(os.Getenv("TEST_BUCKET_KEY"), "renao"),
		Secret: cmp.Or(os.Getenv("TEST_BUCKET_SECRET"), "renao-development"),
	})
}

// newObject returns a name that's free, and removes what's there when the test ends.
func newObject(t *testing.T, b *Bucket) uuid.UUID {
	object := uuid.New()
	t.Cleanup(func() {
		name := object.String()
		if _, err := b.own.DeleteObject(context.Background(), &s3.DeleteObjectInput{Bucket: &b.name, Key: &name}); err != nil {
			t.Error(err)
		}
	})
	return object
}

// link returns one that's for good.
func link(t *testing.T, b *Bucket, object uuid.UUID, good []byte) Link {
	t.Helper()
	l, err := b.Link(t.Context(), object, int64(len(good)), sha256.Sum256(good))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func put(t *testing.T, l Link, body io.Reader, without ...string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, l.URL, body)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range l.Headers {
		req.Header.Set(name, value)
	}
	for _, name := range without {
		req.Header.Del(name)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func expectSize(t *testing.T, b *Bucket, object uuid.UUID, want int64) {
	t.Helper()
	size, err := b.Size(t.Context(), object)
	if want < 0 {
		if !errors.Is(err, ErrMissing) {
			t.Errorf("something is stored: %d bytes, %v", size, err)
		}
		return
	}
	if err != nil || size != want {
		t.Errorf("got %d bytes, %v, want %d", size, err, want)
	}
}

var good = []byte("0123456789")

func TestLink(t *testing.T) {
	b := newBucket(t)
	object := newObject(t, b)
	l := link(t, b, object, good)
	for name := range l.Headers {
		if strings.EqualFold(name, "host") || strings.EqualFold(name, "content-length") {
			t.Errorf("the headers have %s, which the sender sets", name)
		}
	}
	expectSize(t, b, object, -1)
	if status := put(t, l, bytes.NewReader(good)); status != http.StatusOK {
		t.Fatalf("got %d", status)
	}
	expectSize(t, b, object, 10)
}

func TestLinkRunsOut(t *testing.T) {
	b := newBucket(t)
	b.lasts = time.Second
	object := newObject(t, b)
	l := link(t, b, object, good)
	time.Sleep(2500 * time.Millisecond)
	if status := put(t, l, bytes.NewReader(good)); status != http.StatusForbidden {
		t.Errorf("got %d", status)
	}
	expectSize(t, b, object, -1)
}

func TestLinkFixesSize(t *testing.T) {
	b := newBucket(t)
	for what, body := range map[string]io.Reader{
		"larger":         strings.NewReader("0123456789x"),
		"smaller":        strings.NewReader("012345678"),
		"without a size": io.MultiReader(strings.NewReader("0123456789x")),
	} {
		object := newObject(t, b)
		if status := put(t, link(t, b, object, good), body); status < 400 || status >= 500 {
			t.Errorf("%s: got %d", what, status)
		}
		expectSize(t, b, object, -1)
	}
}

func TestLinkFixesChecksum(t *testing.T) {
	b := newBucket(t)
	object := newObject(t, b)
	l := link(t, b, object, good)
	damaged := []byte("0123456780")
	if status := put(t, l, bytes.NewReader(damaged)); status != http.StatusBadRequest {
		t.Errorf("damaged: got %d", status)
	}
	if status := put(t, l, bytes.NewReader(damaged), "X-Amz-Checksum-Sha256"); status != http.StatusForbidden {
		t.Errorf("without the header: got %d", status)
	}
	expectSize(t, b, object, -1)
}

func TestLinkNeverOverwrites(t *testing.T) {
	b := newBucket(t)
	object := newObject(t, b)
	if status := put(t, link(t, b, object, good), bytes.NewReader(good)); status != http.StatusOK {
		t.Fatalf("got %d", status)
	}
	other := []byte("others")
	l := link(t, b, object, other)
	if status := put(t, l, bytes.NewReader(other)); status != http.StatusPreconditionFailed {
		t.Errorf("got %d", status)
	}
	if status := put(t, l, bytes.NewReader(other), "If-None-Match"); status != http.StatusForbidden {
		t.Errorf("without the header: got %d", status)
	}
	expectSize(t, b, object, 10)
}

// In Docker, the server reaches the bucket at another address than everyone else.
func TestOtherAddress(t *testing.T) {
	b := newBucket(t)
	if b.settings.URL.Hostname() != "localhost" {
		t.Skip("this bucket only has one address")
	}
	public := *b.settings.URL
	public.Host = "127.0.0.1:" + public.Port()
	settings := b.settings
	settings.PublicURL = &public
	b = New(settings)
	object := newObject(t, b)
	l := link(t, b, object, good)
	if !strings.HasPrefix(l.URL, public.String()+"/") {
		t.Errorf("the link isn't for %s", public.Host)
	}
	moved := l
	moved.URL = strings.Replace(l.URL, "127.0.0.1", "localhost", 1)
	if status := put(t, moved, bytes.NewReader(good)); status != http.StatusForbidden {
		t.Errorf("at another address: got %d", status)
	}
	if status := put(t, l, bytes.NewReader(good)); status != http.StatusOK {
		t.Errorf("got %d", status)
	}
	expectSize(t, b, object, 10)
}

// get follows a link with this method, and returns what's there.
func get(t *testing.T, method, url string) (status int, body []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}

func TestDownload(t *testing.T) {
	b := newBucket(t)
	object, other := newObject(t, b), newObject(t, b)
	for _, one := range []uuid.UUID{object, other} {
		if status := put(t, link(t, b, one, good), bytes.NewReader(good)); status != http.StatusOK {
			t.Fatalf("got %d", status)
		}
	}
	download := func(object uuid.UUID) string {
		t.Helper()
		l, err := b.Download(t.Context(), object)
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Headers) > 0 {
			t.Errorf("headers have to be sent: %v", l.Headers)
		}
		return l.URL
	}
	url := download(object)
	if status, body := get(t, "GET", url); status != http.StatusOK || !bytes.Equal(body, good) {
		t.Errorf("got %d, %q", status, body)
	}
	if status, _ := get(t, "GET", strings.Replace(url, object.String(), other.String(), 1)); status != http.StatusForbidden {
		t.Errorf("another object: got %d", status)
	}
	for _, method := range []string{"PUT", "DELETE"} {
		if status, _ := get(t, method, url); status != http.StatusForbidden {
			t.Errorf("%s: got %d", method, status)
		}
	}
	expectSize(t, b, object, 10)
	if status, _ := get(t, "GET", download(uuid.New())); status != http.StatusNotFound {
		t.Errorf("one that's gone: got %d", status)
	}
	b.lasts = time.Second
	url = download(object)
	time.Sleep(2500 * time.Millisecond)
	if status, _ := get(t, "GET", url); status != http.StatusForbidden {
		t.Errorf("too late: got %d", status)
	}
}

func TestCheck(t *testing.T) {
	b := newBucket(t)
	if err := b.Check(t.Context()); err != nil {
		t.Error(err)
	}
	settings := b.settings
	settings.Secret = "wrong"
	if err := New(settings).Check(t.Context()); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Errorf("a wrong secret gave %v", err)
	}
}

func TestRemover(t *testing.T) {
	b := newBucket(t)
	r := NewRemover(b.settings)
	goes, stays := newObject(t, b), newObject(t, b)
	for _, object := range []uuid.UUID{goes, stays} {
		put(t, link(t, b, object, []byte("chunk")), strings.NewReader("chunk"))
	}
	for range 2 { // it's fine if it's gone already
		if err := r.Delete(t.Context(), goes); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.Size(t.Context(), goes); !errors.Is(err, ErrMissing) {
		t.Errorf("it's still there: %v", err)
	}
	if n, err := b.Size(t.Context(), stays); err != nil || n != 5 {
		t.Errorf("another one has %d bytes, %v", n, err)
	}
	wrong := b.settings
	wrong.Secret = "wrong"
	if err := NewRemover(wrong).Delete(t.Context(), stays); err == nil || strings.Contains(err.Error(), b.settings.Secret) {
		t.Errorf("with a wrong secret: got %v", err)
	}
}
