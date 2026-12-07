// Package cache provides bounded, process-local document storage.
package cache

import (
	"container/list"
	"sync"
	"time"
)

const (
	// DefaultMaxEntryBytes is the default per-entry serialized byte limit (1 MiB).
	DefaultMaxEntryBytes = 1 << 20
	// DefaultMaxTotalBytes is the default total serialized byte limit across all entries (32 MiB).
	DefaultMaxTotalBytes = 32 << 20

	pointPrefix = "p:"
	queryPrefix = "q:"
)

type entry struct {
	key     string
	data    []byte
	expires time.Time
	query   bool
}
type Cache struct {
	version       uint64
	mu            sync.Mutex
	entries       map[string]*list.Element
	fifo          *list.List
	max           int
	maxEntryBytes int
	maxTotalBytes int
	totalBytes    int
	ttl           time.Duration
	now           func() time.Time
}

func New(max int, ttl time.Duration) *Cache {
	return NewWithBudgets(max, ttl, DefaultMaxEntryBytes, DefaultMaxTotalBytes)
}

// NewWithBudgets constructs a cache bounded by entry count, TTL, and serialized byte budgets.
func NewWithBudgets(max int, ttl time.Duration, maxEntryBytes, maxTotalBytes int) *Cache {
	return &Cache{
		entries:       make(map[string]*list.Element),
		fifo:          list.New(),
		max:           max,
		maxEntryBytes: maxEntryBytes,
		maxTotalBytes: maxTotalBytes,
		ttl:           ttl,
		now:           time.Now,
	}
}

func (c *Cache) Get(key string) ([]byte, bool) {
	return c.get(pointPrefix + key)
}

// GetQuery returns cached serialized bytes for a single-result query key.
func (c *Cache) GetQuery(key string) ([]byte, bool) {
	return c.get(queryPrefix + key)
}

func (c *Cache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	v := e.Value.(entry)
	if !c.now().Before(v.expires) {
		c.remove(e)
		return nil, false
	}
	return append([]byte(nil), v.data...), true
}

func (c *Cache) Put(key string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.put(pointPrefix+key, data, false)
}

func (c *Cache) Version() uint64 { c.mu.Lock(); defer c.mu.Unlock(); return c.version }

func (c *Cache) PutIfVersion(key string, data []byte, version uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version == version {
		c.put(pointPrefix+key, data, false)
	}
}

// PutQueryIfVersion stores a single-result query entry if the cache version has not advanced.
func (c *Cache) PutQueryIfVersion(key string, data []byte, version uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version == version {
		c.put(queryPrefix+key, data, true)
	}
}

func (c *Cache) put(key string, data []byte, isQuery bool) {
	if c.max <= 0 || c.ttl <= 0 || c.maxEntryBytes <= 0 || c.maxTotalBytes <= 0 {
		return
	}
	if e, ok := c.entries[key]; ok {
		c.remove(e)
	}
	if len(data) > c.maxEntryBytes || len(data) > c.maxTotalBytes {
		return
	}
	for c.fifo.Len() >= c.max || c.totalBytes+len(data) > c.maxTotalBytes {
		c.remove(c.fifo.Front())
	}
	copied := append([]byte(nil), data...)
	c.totalBytes += len(copied)
	c.entries[key] = c.fifo.PushBack(entry{
		key:     key,
		data:    copied,
		expires: c.now().Add(c.ttl),
		query:   isQuery,
	})
}

func (c *Cache) Delete(key string) {
	c.deleteKey(pointPrefix + key)
}

// DeleteQuery removes a cached single-result query entry.
func (c *Cache) DeleteQuery(key string) {
	c.deleteKey(queryPrefix + key)
}

func (c *Cache) deleteKey(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		c.remove(e)
	}
}

// Invalidate evicts the specified point keys and all cached query entries,
// advancing the cache version so concurrent in-flight reads cannot refill stale data.
func (c *Cache) Invalidate(keys ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.version++
	for _, key := range keys {
		if e, ok := c.entries[pointPrefix+key]; ok {
			c.remove(e)
		}
	}
	for e := c.fifo.Front(); e != nil; {
		next := e.Next()
		if e.Value.(entry).query {
			c.remove(e)
		}
		e = next
	}
}

func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.version++
	clear(c.entries)
	c.fifo.Init()
	c.totalBytes = 0
}

func (c *Cache) remove(e *list.Element) {
	v := e.Value.(entry)
	c.totalBytes -= len(v.data)
	delete(c.entries, v.key)
	c.fifo.Remove(e)
}
