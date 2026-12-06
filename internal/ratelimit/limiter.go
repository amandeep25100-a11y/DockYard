// Package ratelimit provides a small in-process sliding-window limiter.
//
// Dockyard is single-node by design, so an in-process limiter is honest and
// sufficient; a multi-node deployment would need a shared store and that is
// documented as a limitation rather than pretended away.
package ratelimit

import (
	"sync"
	"time"
)

type Limiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string][]time.Time
	lastGC time.Time
}

func New(limit int, window time.Duration) *Limiter {
	if limit <= 0 {
		limit = 60
	}
	if window <= 0 {
		window = time.Minute
	}
	return &Limiter{limit: limit, window: window, hits: map[string][]time.Time{}, lastGC: time.Now()}
}

// Allow records one event for key and reports whether it is within the window.
func (l *Limiter) Allow(key string) bool {
	return l.AllowN(key, 1)
}

func (l *Limiter) AllowN(key string, n int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-l.window)
	list := l.hits[key]
	kept := list[:0]
	for _, t := range list {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept)+n > l.limit {
		l.hits[key] = kept
		return false
	}
	for i := 0; i < n; i++ {
		kept = append(kept, now)
	}
	l.hits[key] = kept
	l.gcLocked(now)
	return true
}

// Reset clears the history for a key (used after a successful login).
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.hits, key)
	l.mu.Unlock()
}

// RetryAfter reports how long until the key has capacity again.
func (l *Limiter) RetryAfter(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.hits[key]
	if len(list) == 0 {
		return 0
	}
	oldest := list[0]
	remaining := l.window - time.Since(oldest)
	if remaining < 0 {
		return 0
	}
	return remaining
}

func (l *Limiter) gcLocked(now time.Time) {
	if now.Sub(l.lastGC) < 5*time.Minute {
		return
	}
	l.lastGC = now
	cutoff := now.Add(-l.window)
	for k, list := range l.hits {
		if len(list) == 0 || list[len(list)-1].Before(cutoff) {
			delete(l.hits, k)
		}
	}
}
