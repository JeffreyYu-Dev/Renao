// Package bucket keeps encrypted chunks. It's the only part that knows S3, so any bucket
// with that interface can be used, with other settings.
package bucket

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// linkLasts is how long a link can be used.
const linkLasts = 15 * time.Minute

// ErrMissing means that an object isn't in the bucket.
var ErrMissing = errors.New("it isn't in the bucket")

// Settings say which bucket it is.
type Settings struct {
	URL *url.URL // where the server reaches it
	// PublicURL is where people's computers reach it. A link only works at the address
	// that it was signed for.
	PublicURL    *url.URL
	Region, Name string
	Key, Secret  string
}

// Link lets anybody who has it put one certain object in the bucket, or get one. Never log it.
type Link struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"` // they have to be sent too
}

// Bucket is safe for concurrent use.
type Bucket struct {
	settings Settings
	name     string
	own      *s3.Client        // for the server's own requests
	signer   *s3.PresignClient // for those of others
	lasts    time.Duration
}

// New returns the bucket. It doesn't connect to it, see Check.
func New(s Settings) *Bucket {
	at := func(address *url.URL) *s3.Client {
		return s3.New(s3.Options{
			BaseEndpoint: aws.String(address.String()),
			Region:       s.Region,
			UsePathStyle: true,
			Credentials:  credentials.NewStaticCredentialsProvider(s.Key, s.Secret, ""),
			// Links have their own checksum, and not every bucket knows the usual ones.
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		})
	}
	return &Bucket{settings: s, name: s.Name, own: at(s.URL), signer: s3.NewPresignClient(at(s.PublicURL)), lasts: linkLasts}
}

// Check returns an error if the bucket can't be used.
func (b *Bucket) Check(ctx context.Context) error {
	if _, err := b.own.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &b.name}); err != nil {
		return fmt.Errorf("reach the bucket: %w", err)
	}
	return nil
}

// Link returns one to put an object with this size and checksum in the bucket. It never
// replaces an object that's there already. The bucket then answers 412.
func (b *Bucket) Link(ctx context.Context, object uuid.UUID, size int64, sha256 [32]byte) (Link, error) {
	signed, err := b.signer.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:         &b.name,
		Key:            aws.String(object.String()),
		ContentLength:  &size,
		ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(sha256[:])),
		IfNoneMatch:    aws.String("*"),
	}, s3.WithPresignExpires(b.lasts))
	if err != nil {
		return Link{}, fmt.Errorf("sign a link: %w", err)
	}
	return linkOf(signed.URL, signed.SignedHeader), nil
}

// Download returns a link to get an object.
func (b *Bucket) Download(ctx context.Context, object uuid.UUID) (Link, error) {
	signed, err := b.signer.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &b.name, Key: aws.String(object.String())},
		s3.WithPresignExpires(b.lasts))
	if err != nil {
		return Link{}, fmt.Errorf("sign a link: %w", err)
	}
	return linkOf(signed.URL, signed.SignedHeader), nil
}

func linkOf(url string, headers http.Header) Link {
	link := Link{URL: url, Headers: map[string]string{}}
	for name, values := range headers {
		// Whoever uses the link sets these itself.
		if name = http.CanonicalHeaderKey(name); name != "Host" && name != "Content-Length" {
			link.Headers[name] = strings.Join(values, ",")
		}
	}
	return link
}

// Size returns how large an object is, or ErrMissing.
func (b *Bucket) Size(ctx context.Context, object uuid.UUID) (int64, error) {
	head, err := b.own.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &b.name, Key: aws.String(object.String())})
	if _, missing := errors.AsType[*types.NotFound](err); missing {
		return 0, ErrMissing
	}
	if err != nil {
		return 0, fmt.Errorf("look in the bucket: %w", err)
	}
	return aws.ToInt64(head.ContentLength), nil
}
