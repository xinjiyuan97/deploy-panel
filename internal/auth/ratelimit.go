package auth

import (
	"sync"
	"time"
)

// rateLimiter is a fixed-window counter keyed by "ip|username".
//
// Keying on the pair rather than the IP alone means one user fat-fingering their
// password does not lock out everyone behind the same NAT, while a spray across
// many usernames from one IP still gets throttled per target account. It is a
// speed bump against online guessing, not a defence against a distributed
// attacker — bcrypt cost is what carries that load.
type rateLimiter struct {
	mu      sync.Mutex
	entries map[string]*window
	max     int
	period  time.Duration
}

type window struct {
	count int
	reset time.Time
}

func newRateLimiter(max int, period time.Duration) *rateLimiter {
	rl := &rateLimiter{
		entries: make(map[string]*window),
		max:     max,
		period:  period,
	}
	go rl.gc()
	return rl
}

func (rl *rateLimiter) allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	w, ok := rl.entries[key]
	if !ok || now.After(w.reset) {
		rl.entries[key] = &window{count: 1, reset: now.Add(rl.period)}
		return true
	}
	if w.count >= rl.max {
		return false
	}
	w.count++
	return true
}

func (rl *rateLimiter) reset(key string) {
	rl.mu.Lock()
	delete(rl.entries, key)
	rl.mu.Unlock()
}

func (rl *rateLimiter) gc() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		rl.mu.Lock()
		for k, w := range rl.entries {
			if now.After(w.reset) {
				delete(rl.entries, k)
			}
		}
		rl.mu.Unlock()
	}
}
