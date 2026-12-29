package art

import (
	"errors"
	"sync"
	"time"

	"github.com/fmtracker/femme/internal/upstream"
)

// errNotCached is the answer for a key the cache knows nothing about.
var errNotCached = errors.New("not cached")

const (
	cacheMaxEntries = 2048
	cacheMaxBytes   = 64 << 20
	// A miss is short, as a new release may turn up.
	cacheMissTTL = time.Hour
	// A source that limits requests may have it later.
	cacheRestTTL = 5 * time.Minute
)

// cache is an in-memory TTL cache of art, and of what no source has, bounded to cacheMaxEntries and cacheMaxBytes.
type cache struct {
	ttl   time.Duration
	mu    sync.Mutex
	items map[string]cacheItem
	bytes int
}

type cacheItem struct {
	art  *Image
	err  error // instead of art
	size int
	exp  time.Time
}

func newCache(ttl time.Duration) *cache {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &cache{ttl: ttl, items: map[string]cacheItem{}}
}

// Get returns the art or the error that is stored, or errNotCached.
func (c *cache) Get(key string) (*Image, error) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.items[key]
	if !ok {
		return nil, errNotCached
	}
	if now.After(it.exp) {
		c.remove(key)
		return nil, errNotCached
	}
	return it.art, it.err
}

func (c *cache) Set(key string, a *Image) {
	ttl := c.ttl
	if a.Guess {
		ttl = min(ttl, cacheMissTTL)
	}
	// The capacity is what the body holds in memory.
	c.set(key, cacheItem{art: a, size: cap(a.Body)}, ttl)
}

func (c *cache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.items)
	c.bytes = 0
}

// SetError remembers that no source has it, or for less long that one limits requests. Other errors may be gone at once.
func (c *cache) SetError(key string, err error) {
	switch {
	case errors.Is(err, upstream.ErrNotFound):
		c.set(key, cacheItem{err: upstream.ErrNotFound}, min(c.ttl, cacheMissTTL))
	case errors.Is(err, errResting):
		c.set(key, cacheItem{err: errResting}, min(c.ttl, cacheRestTTL))
	}
}

func (c *cache) set(key string, it cacheItem, ttl time.Duration) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(key)
	full := func() bool {
		return len(c.items) >= cacheMaxEntries || c.bytes+it.size > cacheMaxBytes
	}
	if full() {
		for k, it := range c.items {
			if now.After(it.exp) {
				c.remove(k)
			}
		}
		// Still full: evict arbitrary entries (map order is random).
		for k := range c.items {
			if !full() {
				break
			}
			c.remove(k)
		}
	}
	it.exp = now.Add(ttl)
	c.items[key] = it
	c.bytes += it.size
}

func (c *cache) remove(key string) {
	if it, ok := c.items[key]; ok {
		c.bytes -= it.size
		delete(c.items, key)
	}
}
