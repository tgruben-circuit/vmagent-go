package scheduler

import (
	"errors"
	"sync"

	"github.com/nats-io/nats.go"
)

// ErrKeyNotFound is returned by KVStore.Get when the key does not exist.
var ErrKeyNotFound = errors.New("key not found")

// KVStore abstracts NATS KeyValue for testability.
type KVStore interface {
	Get(key string) ([]byte, error)
	Put(key string, value []byte) (uint64, error)
	Delete(key string) error
	Keys() ([]string, error)
}

// ── MemoryKVStore ──────────────────────────────────────────────────────────

// MemoryKVStore is an in-memory KVStore for tests.
type MemoryKVStore struct {
	data map[string][]byte
	mu   sync.RWMutex
	seq  uint64
}

// NewMemoryKVStore returns a ready-to-use MemoryKVStore.
func NewMemoryKVStore() *MemoryKVStore {
	return &MemoryKVStore{data: make(map[string][]byte)}
}

func (m *MemoryKVStore) Get(key string) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[key]
	if !ok {
		return nil, ErrKeyNotFound
	}
	// Return a copy so callers can't mutate the store.
	cp := make([]byte, len(v))
	copy(cp, v)
	return cp, nil
}

func (m *MemoryKVStore) Put(key string, value []byte) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(value))
	copy(cp, value)
	m.data[key] = cp
	m.seq++
	return m.seq, nil
}

func (m *MemoryKVStore) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
	return nil
}

func (m *MemoryKVStore) Keys() ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	keys := make([]string, 0, len(m.data))
	for k := range m.data {
		keys = append(keys, k)
	}
	return keys, nil
}

// ── NATSKVAdapter ──────────────────────────────────────────────────────────

// NATSKVAdapter wraps a nats.KeyValue to implement KVStore.
type NATSKVAdapter struct {
	kv nats.KeyValue
}

// NewNATSKVAdapter returns a KVStore backed by a NATS KV bucket.
func NewNATSKVAdapter(kv nats.KeyValue) *NATSKVAdapter {
	return &NATSKVAdapter{kv: kv}
}

func (a *NATSKVAdapter) Get(key string) ([]byte, error) {
	entry, err := a.kv.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, ErrKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	return entry.Value(), nil
}

func (a *NATSKVAdapter) Put(key string, value []byte) (uint64, error) {
	return a.kv.Put(key, value)
}

func (a *NATSKVAdapter) Delete(key string) error {
	return a.kv.Delete(key)
}

func (a *NATSKVAdapter) Keys() ([]string, error) {
	return a.kv.Keys()
}
