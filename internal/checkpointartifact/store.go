package checkpointartifact

import (
	"context"
	"io"
)

// Store is an immutable object store. Put must be idempotent for the same
// content-addressed key and must not make partial bytes visible to Get.
type Store interface {
	Put(ctx context.Context, key string, body io.Reader, size int64, digest string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
}
