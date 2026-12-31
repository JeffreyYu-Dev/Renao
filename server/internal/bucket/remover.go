package bucket

import (
	"context"
	"fmt"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Remover deletes objects. It's apart from Bucket, because only the job that cleans up may, with credentials of
// its own. It is safe for concurrent use.
type Remover struct{ bucket *Bucket }

// NewRemover returns one for the bucket that s says, with a key that may delete.
func NewRemover(s Settings) *Remover { return &Remover{New(s)} }

// Delete deletes an object. It's fine if there's none.
func (r *Remover) Delete(ctx context.Context, object uuid.UUID) error {
	if _, err := r.bucket.own.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &r.bucket.name, Key: aws.String(object.String())}); err != nil {
		return fmt.Errorf("delete from the bucket: %w", err)
	}
	return nil
}
