package mcp

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Default per-token request limits of the MCP endpoint.
const (
	RateLimitPerMinute = 60
	RateLimitPerHour   = 1000
)

// rateLimiter is an in-memory sliding-window limiter keyed by token ID.
type rateLimiter struct {
	perMinute, perHour int
	now                func() time.Time

	mu        sync.Mutex
	hits      map[string][]time.Time
	lastSweep time.Time
}

func newRateLimiter(perMinute, perHour int) *rateLimiter {
	return &rateLimiter{perMinute: perMinute, perHour: perHour, now: time.Now, hits: map[string][]time.Time{}}
}

// allow records a request of the key. When over a limit it returns false and
// how long to wait until a slot frees up.
func (l *rateLimiter) allow(key string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)

	h := l.hits[key]
	// Drop what is older than the hour: it counts for nothing.
	i := 0
	for i < len(h) && now.Sub(h[i]) >= time.Hour {
		i++
	}
	h = h[i:]

	if len(h) >= l.perHour {
		l.hits[key] = h
		return false, h[len(h)-l.perHour].Add(time.Hour).Sub(now)
	}
	if len(h) >= l.perMinute {
		if t := h[len(h)-l.perMinute]; now.Sub(t) < time.Minute {
			l.hits[key] = h
			return false, t.Add(time.Minute).Sub(now)
		}
	}
	l.hits[key] = append(h, now)
	return true, 0
}

// sweep forgets keys idle for over an hour, at most once a minute.
func (l *rateLimiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < time.Minute {
		return
	}
	l.lastSweep = now
	for k, h := range l.hits {
		if len(h) == 0 || now.Sub(h[len(h)-1]) >= time.Hour {
			delete(l.hits, k)
		}
	}
}

func tooManyRequests(w http.ResponseWriter, wait time.Duration) {
	secs := int(wait.Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	http.Error(w, "rate limit exceeded, retry in "+strconv.Itoa(secs)+" s", http.StatusTooManyRequests)
}
