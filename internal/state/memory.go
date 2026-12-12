package state

import (
	"context"
	"sync"
	"time"
)

type memoryObject struct {
	data []byte
	meta objectMeta
}

type memoryObjects struct {
	mu      sync.Mutex
	now     func() time.Time
	items   map[string]memoryObject
	counter int64
}

func (m *memoryObjects) read(_ context.Context, name string) ([]byte, objectMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.items[name]
	if !ok {
		return nil, objectMeta{}, errNotFound
	}
	return append([]byte(nil), item.data...), item.meta, nil
}

func (m *memoryObjects) write(_ context.Context, name string, data []byte, generation int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items[name].meta.generation != generation {
		return 0, errConflict
	}
	m.counter++
	m.items[name] = memoryObject{
		data: append([]byte(nil), data...),
		meta: objectMeta{generation: m.counter, created: m.now()},
	}
	return m.counter, nil
}

func (m *memoryObjects) remove(_ context.Context, name string, generation int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.items[name]
	if !ok {
		return errNotFound
	}
	if item.meta.generation != generation {
		return errConflict
	}
	delete(m.items, name)
	return nil
}

// Memory はメモリ上に保存するバックエンドで、テストに使う。Open で作った Store どうしは保存先を共有する。
type Memory struct {
	objects *memoryObjects
	lockTTL time.Duration
	now     func() time.Time
}

// NewMemory は Memory を作る。
func NewMemory(lockTTL time.Duration, now func() time.Time) *Memory {
	return &Memory{
		objects: &memoryObjects{now: now, items: make(map[string]memoryObject)},
		lockTTL: lockTTL,
		now:     now,
	}
}

// Open は1つの実行に相当する Store を返す。
func (m *Memory) Open() (*Store, error) {
	return newStore(m.objects, m.lockTTL, m.now)
}
