package art

import (
	"maps"
	"sync"
	"time"

	"github.com/fmtracker/femme/internal/logx"
)

// Long, as searches are few. A new release may turn up, so nothing found is asked again sooner.
const (
	imagesTTL     = 30 * 24 * time.Hour
	imagesMissTTL = 7 * 24 * time.Hour
	imagesMax     = 10_000
)

// images remembers what searches found, also when that was nothing.
type images struct {
	mu    sync.Mutex
	items map[string]imagesItem
}

type imagesItem struct {
	Images  []spotifyImage `json:"images"`
	Expires time.Time      `json:"expires"`
}

func (m *images) get(key string) ([]spotifyImage, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[key]
	return it.Images, ok && time.Now().Before(it.Expires)
}

func (m *images) drop(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, key)
}

// snapshot returns a copy of what has not expired.
func (m *images) snapshot() map[string]imagesItem {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(m.items, func(_ string, it imagesItem) bool { return !now.Before(it.Expires) })
	return maps.Clone(m.items)
}

func (m *images) restore(items map[string]imagesItem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = items
}

func (m *images) set(key string, found []spotifyImage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items == nil {
		m.items = map[string]imagesItem{}
	}
	if len(m.items) >= imagesMax {
		// Map order is random, so this drops an arbitrary one.
		for k := range m.items {
			delete(m.items, k)
			break
		}
	}
	ttl := imagesTTL
	if len(found) == 0 {
		ttl = imagesMissTTL
	}
	m.items[key] = imagesItem{Images: found, Expires: time.Now().Add(ttl)}
}

// searchCount logs how many searches each hour had, to set the budget by. An hour is logged when
// the first search after it comes.
type searchCount struct {
	mu         sync.Mutex
	hour       time.Time
	sent, held int
}

func (c *searchCount) add(now time.Time, allowed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if hour := now.Truncate(time.Hour); !hour.Equal(c.hour) {
		if c.sent+c.held > 0 {
			logx.Info("art", "spotify: %d searches in the hour from %s, %d more held back by our limit", c.sent, c.hour.UTC().Format("15:04"), c.held)
		}
		c.hour, c.sent, c.held = hour, 0, 0
	}
	if allowed {
		c.sent++
	} else {
		c.held++
	}
}
