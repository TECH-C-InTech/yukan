package state

import (
	"context"
	"errors"
	"testing"
	"time"
)

const testTTL = 20 * time.Minute

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestStores(t *testing.T) (*fakeClock, func() *Store) {
	t.Helper()
	clock := &fakeClock{t: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	memory := NewMemory(testTTL, clock.now)
	return clock, func() *Store {
		t.Helper()
		store, err := memory.Open()
		if err != nil {
			t.Fatalf("Open error = %v", err)
		}
		return store
	}
}

func mustLock(t *testing.T, store *Store, key string) (func(context.Context) error, bool) {
	t.Helper()
	unlock, ok, err := store.Lock(t.Context(), key)
	if err != nil {
		t.Fatalf("Lock error = %v", err)
	}
	return unlock, ok
}

func TestLockIsExclusive(t *testing.T) {
	_, open := newTestStores(t)
	first, second := open(), open()

	if _, ok := mustLock(t, first, "prod/2026-12-12"); !ok {
		t.Fatal("first lock should succeed")
	}
	if _, ok := mustLock(t, second, "prod/2026-12-12"); ok {
		t.Error("second lock should fail while the first is held")
	}
	if _, ok := mustLock(t, second, "prod/2026-12-13"); !ok {
		t.Error("lock for another key should succeed")
	}
}

func TestLockCanBeTakenAfterUnlock(t *testing.T) {
	_, open := newTestStores(t)
	first, second := open(), open()

	unlock, _ := mustLock(t, first, "k")
	if err := unlock(t.Context()); err != nil {
		t.Fatalf("unlock error = %v", err)
	}
	if _, ok := mustLock(t, second, "k"); !ok {
		t.Error("lock should succeed after unlock")
	}
}

func TestLockExpiry(t *testing.T) {
	tests := []struct {
		name    string
		elapsed time.Duration
		wantOK  bool
	}{
		{"期限の直前は奪えない", testTTL - time.Second, false},
		{"期限ちょうどで奪える", testTTL, true},
		{"期限を過ぎたら奪える", testTTL + time.Minute, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock, open := newTestStores(t)
			crashed, next := open(), open()

			mustLock(t, crashed, "k")
			clock.advance(tt.elapsed)

			if _, ok := mustLock(t, next, "k"); ok != tt.wantOK {
				t.Errorf("ok = %v, want %v", ok, tt.wantOK)
			}
		})
	}
}

func TestExpiredLockIsTakenByOnlyOne(t *testing.T) {
	clock, open := newTestStores(t)
	crashed, a, b := open(), open(), open()

	mustLock(t, crashed, "k")
	clock.advance(testTTL + time.Minute)

	if _, ok := mustLock(t, a, "k"); !ok {
		t.Fatal("a should take over the expired lock")
	}
	if _, ok := mustLock(t, b, "k"); ok {
		t.Error("b should not take the lock a just took")
	}
}

func TestStaleUnlockDoesNotReleaseNewHolder(t *testing.T) {
	clock, open := newTestStores(t)
	slow, next, third := open(), open(), open()

	staleUnlock, _ := mustLock(t, slow, "k")
	clock.advance(testTTL + time.Minute)
	mustLock(t, next, "k")

	if err := staleUnlock(t.Context()); err != nil {
		t.Fatalf("stale unlock error = %v", err)
	}
	if _, ok := mustLock(t, third, "k"); ok {
		t.Error("stale unlock must not release the lock of the new holder")
	}
}

func TestLockIsReentrantForSameStore(t *testing.T) {
	_, open := newTestStores(t)
	store := open()

	mustLock(t, store, "k")
	if _, ok := mustLock(t, store, "k"); !ok {
		t.Error("the holder should be able to confirm its own lock")
	}
}

func TestLoadMissing(t *testing.T) {
	_, open := newTestStores(t)

	record, generation, err := open().Load(t.Context(), "k")
	if err != nil {
		t.Fatalf("Load error = %v", err)
	}
	if record != nil || generation != 0 {
		t.Errorf("record = %+v, generation = %d, want nil and 0", record, generation)
	}
}

func TestSaveAndLoad(t *testing.T) {
	clock, open := newTestStores(t)
	store := open()

	want := Record{
		Status:   StatusPosting,
		Summary:  Summary{Content: "header"},
		Messages: []Message{{Kind: KindHeader, ID: "1"}},
	}
	generation, err := store.Save(t.Context(), "k", want, 0)
	if err != nil {
		t.Fatalf("Save error = %v", err)
	}

	got, loaded, err := open().Load(t.Context(), "k")
	if err != nil {
		t.Fatalf("Load error = %v", err)
	}
	if loaded != generation {
		t.Errorf("generation = %d, want %d", loaded, generation)
	}
	if got.Status != want.Status || got.Summary.Content != "header" || len(got.Messages) != 1 || got.Messages[0].ID != "1" {
		t.Errorf("record = %+v", got)
	}
	if !got.UpdatedAt.Equal(clock.now()) {
		t.Errorf("UpdatedAt = %s, want %s", got.UpdatedAt, clock.now())
	}
}

func TestSaveRejectsStaleGeneration(t *testing.T) {
	_, open := newTestStores(t)
	a, b := open(), open()

	first, err := a.Save(t.Context(), "k", Record{Status: StatusGenerated}, 0)
	if err != nil {
		t.Fatalf("Save error = %v", err)
	}
	if _, err := b.Save(t.Context(), "k", Record{Status: StatusPosting}, first); err != nil {
		t.Fatalf("Save error = %v", err)
	}

	if _, err := a.Save(t.Context(), "k", Record{Status: StatusPosted}, first); !errors.Is(err, errConflict) {
		t.Errorf("Save with stale generation error = %v, want errConflict", err)
	}
	if _, err := a.Save(t.Context(), "k", Record{Status: StatusGenerated}, 0); !errors.Is(err, errConflict) {
		t.Errorf("Save as new over existing state error = %v, want errConflict", err)
	}
}
