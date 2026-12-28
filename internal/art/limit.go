package art

import (
	"slices"
	"sync"
	"time"
)

// window allows max requests in any period of the given length. It never waits.
type window struct {
	max    int
	period time.Duration

	mu    sync.Mutex
	taken []time.Time // oldest first
}

func (w *window) take(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for len(w.taken) > 0 && now.Sub(w.taken[0]) >= w.period {
		w.taken = w.taken[1:]
	}
	if len(w.taken) >= w.max {
		return false
	}
	w.taken = append(w.taken, now)
	return true
}

func (w *window) snapshot() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.taken)
}

func (w *window) restore(taken []time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.taken = taken
}

// budget is a token bucket: up to burst requests at once, refilled at
// perSec. It never waits; callers skip the source when it is spent.
type budget struct {
	perSec float64
	burst  float64

	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func newBudget(perSec, burst float64) *budget {
	return &budget{perSec: perSec, burst: burst, tokens: burst}
}

func (b *budget) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if !b.last.IsZero() {
		b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.perSec)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
