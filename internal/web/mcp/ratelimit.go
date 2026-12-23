package mcp

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Default per-token request limits of the MCP endpoint.
const (
	RateLimitPerMinute = 120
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

// Limits of the tools that send mail, per user (all of a user's tokens share them). They come on top of the
// request limits above.
const (
	TestEmailsPerHour = 20 // test emails (one address of one call counts one)
	PilotsPerHour     = 3  // pilot launches per user, counted from the database (send_jobs.mcp_user_id)
)

// quota is a sliding window over a time span that takes several units at
// once: all of them or none.
type quota struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu   sync.Mutex
	hits map[string][]time.Time
}

func newQuota(limit int, window time.Duration) *quota {
	return &quota{limit: limit, window: window, now: time.Now, hits: map[string][]time.Time{}}
}

// take records n units of the key. When they do not fit it records nothing
// and returns how long to wait until they would.
func (q *quota) take(key string, n int) (bool, time.Duration) {
	now := q.now()
	q.mu.Lock()
	defer q.mu.Unlock()
	h := q.hits[key]
	i := 0
	for i < len(h) && now.Sub(h[i]) >= q.window {
		i++
	}
	h = h[i:]
	if n > q.limit {
		q.hits[key] = h
		return false, q.window
	}
	if over := len(h) + n - q.limit; over > 0 {
		q.hits[key] = h
		return false, h[over-1].Add(q.window).Sub(now)
	}
	for range n {
		h = append(h, now)
	}
	q.hits[key] = h
	// forget idle keys so the map does not grow
	for k, v := range q.hits {
		if k != key && len(v) > 0 && now.Sub(v[len(v)-1]) >= q.window {
			delete(q.hits, k)
		}
	}
	return true, 0
}
