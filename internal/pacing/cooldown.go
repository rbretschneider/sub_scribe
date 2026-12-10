package pacing

import (
	"sync"
	"time"
)

// Cooldown records, per provider, a time before which no request should be made
// to that provider. It is what makes a throttle backoff global instead of
// per-task: when one scan or download trips a provider's session rate-limit,
// every other task bound for the same provider waits out the one window rather
// than immediately hitting it again. Without this, deferring the single task
// that was refused and then starting the next of hundreds of queued tasks keeps
// the provider's limit alive indefinitely — the rate-limit is per session, so
// the backoff has to be too.
//
// Keys are provider identifiers (a host such as "youtube.com"), so one
// provider's cooldown never stalls another's work. Safe for concurrent use by
// every worker.
type Cooldown struct {
	mu    sync.Mutex
	until map[string]time.Time
}

// NewCooldown returns an empty Cooldown with nothing yet cooling down.
func NewCooldown() *Cooldown {
	return &Cooldown{until: make(map[string]time.Time)}
}

// Trip records that key is cooling down until deadline. It only ever extends an
// active cooldown, never shortens it, so a later, shorter backoff cannot cut a
// longer one short.
func (c *Cooldown) Trip(key string, deadline time.Time) {
	if key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if current, ok := c.until[key]; !ok || deadline.After(current) {
		c.until[key] = deadline
	}
}

// Until reports the active cooldown deadline for key as of now, or ok=false when
// the key is not cooling down. An elapsed cooldown reports false and is cleared,
// so the map does not grow without bound as providers recover.
func (c *Cooldown) Until(key string, now time.Time) (time.Time, bool) {
	if key == "" {
		return time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	deadline, ok := c.until[key]
	if !ok {
		return time.Time{}, false
	}
	if !deadline.After(now) {
		delete(c.until, key)
		return time.Time{}, false
	}
	return deadline, true
}
