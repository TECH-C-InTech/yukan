package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"cloud.google.com/go/storage"
)

func TestGCSAgainstRealBucket(t *testing.T) {
	bucket := os.Getenv("YUKAN_TEST_STATE_BUCKET")
	if bucket == "" {
		t.Skip("YUKAN_TEST_STATE_BUCKET is not set")
	}
	ctx := t.Context()

	client, err := storage.NewClient(ctx)
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	backend := &gcsObjects{bucket: client.Bucket(bucket)}
	open := func(ttl time.Duration) *Store {
		t.Helper()
		store, err := newStore(backend, ttl, time.Now)
		if err != nil {
			t.Fatalf("newStore error = %v", err)
		}
		return store
	}
	key := fmt.Sprintf("selftest/%d", time.Now().UnixNano())
	t.Cleanup(func() {
		for _, name := range []string{lockName(key), stateName(key)} {
			if _, meta, err := backend.read(context.Background(), name); err == nil {
				_ = backend.remove(context.Background(), name, meta.generation)
			}
		}
	})

	first, second := open(time.Hour), open(time.Hour)

	unlock, ok, err := first.Lock(ctx, key)
	if err != nil || !ok {
		t.Fatalf("first Lock ok = %v, err = %v", ok, err)
	}
	if _, ok, err := second.Lock(ctx, key); err != nil || ok {
		t.Fatalf("second Lock ok = %v, err = %v, want not acquired", ok, err)
	}
	if _, ok, err := first.Lock(ctx, key); err != nil || !ok {
		t.Fatalf("holder Lock ok = %v, err = %v, want acquired", ok, err)
	}
	if _, ok, err := open(0).Lock(ctx, key); err != nil || !ok {
		t.Fatalf("takeover of expired lock ok = %v, err = %v, want acquired", ok, err)
	}
	if err := unlock(ctx); err != nil {
		t.Fatalf("stale unlock error = %v", err)
	}
	if _, ok, err := second.Lock(ctx, key); err != nil || ok {
		t.Fatalf("Lock after stale unlock ok = %v, err = %v, want not acquired", ok, err)
	}

	if record, generation, err := first.Load(ctx, key); err != nil || record != nil || generation != 0 {
		t.Fatalf("Load missing = %+v, %d, %v", record, generation, err)
	}
	generation, err := first.Save(ctx, key, Record{Status: StatusGenerated, Summary: Summary{Content: "header"}}, 0)
	if err != nil {
		t.Fatalf("Save error = %v", err)
	}
	if _, err := second.Save(ctx, key, Record{Status: StatusGenerated}, 0); !errors.Is(err, errConflict) {
		t.Fatalf("Save as new over existing error = %v, want errConflict", err)
	}
	next, err := second.Save(ctx, key, Record{Status: StatusPosting, Summary: Summary{Content: "header"}}, generation)
	if err != nil {
		t.Fatalf("Save with current generation error = %v", err)
	}
	if _, err := first.Save(ctx, key, Record{Status: StatusPosted}, generation); !errors.Is(err, errConflict) {
		t.Fatalf("Save with stale generation error = %v, want errConflict", err)
	}
	record, loaded, err := first.Load(ctx, key)
	if err != nil {
		t.Fatalf("Load error = %v", err)
	}
	if loaded != next || record.Status != StatusPosting || record.Summary.Content != "header" {
		t.Errorf("record = %+v, generation = %d, want posting at %d", record, loaded, next)
	}
}
