package state

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
)

type gcsObjects struct {
	bucket *storage.BucketHandle
}

func (g *gcsObjects) read(ctx context.Context, name string) ([]byte, objectMeta, error) {
	reader, err := g.bucket.Object(name).NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, objectMeta{}, errNotFound
	}
	if err != nil {
		return nil, objectMeta{}, err
	}
	defer func() { _ = reader.Close() }()

	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, objectMeta{}, err
	}
	return data, objectMeta{generation: reader.Attrs.Generation, created: reader.Attrs.LastModified}, nil
}

func (g *gcsObjects) write(ctx context.Context, name string, data []byte, generation int64) (int64, error) {
	conditions := storage.Conditions{GenerationMatch: generation}
	if generation == 0 {
		conditions = storage.Conditions{DoesNotExist: true}
	}

	writer := g.bucket.Object(name).If(conditions).NewWriter(ctx)
	writer.ContentType = "application/json"
	if _, err := writer.Write(data); err != nil {
		_ = writer.Close()
		return 0, conflictOr(err)
	}
	if err := writer.Close(); err != nil {
		return 0, conflictOr(err)
	}
	return writer.Attrs().Generation, nil
}

func (g *gcsObjects) remove(ctx context.Context, name string, generation int64) error {
	err := g.bucket.Object(name).If(storage.Conditions{GenerationMatch: generation}).Delete(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return errNotFound
	}
	return conflictOr(err)
}

func conflictOr(err error) error {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed {
		return errConflict
	}
	return err
}

// NewGCS は Cloud Storage のバケットに保存する Store を返す。
func NewGCS(client *storage.Client, bucket string, lockTTL time.Duration) (*Store, error) {
	return newStore(&gcsObjects{bucket: client.Bucket(bucket)}, lockTTL, time.Now)
}
