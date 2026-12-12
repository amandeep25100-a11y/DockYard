package docker

import (
	"context"
	"math/rand/v2"
	"time"
)

// The engine can be briefly unavailable: it restarts, it is upgraded, the
// socket is replaced. A read that fails for that reason says nothing about the
// resources Dockyard manages, so reads are retried a bounded number of times
// before the caller is told the engine is unavailable.
//
// Writes are never retried here. A create, start or remove that may have
// reached the engine is retried only by the caller that can determine what
// actually happened, using its own idempotency rule.

// RetryPolicy bounds a retried read.
type RetryPolicy struct {
	// Attempts is the total number of attempts, including the first one.
	Attempts int
	// Base is the delay before the second attempt. It doubles per attempt.
	Base time.Duration
	// Max caps a single delay.
	Max time.Duration
}

// DefaultRetry is used by every client that does not set its own policy. Four
// attempts finish in a few seconds, which is longer than a socket replacement
// and shorter than a reconciliation interval.
var DefaultRetry = RetryPolicy{Attempts: 4, Base: 100 * time.Millisecond, Max: 2 * time.Second}

// IsUnavailable reports whether an error means "the engine did not answer"
// rather than "the engine answered and the resource is different". The
// distinction matters: a 404 proves absence, a connection error proves nothing.
func IsUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var ae *APIError
	if errorsAs(err, &ae) {
		// The engine answered but cannot serve the request right now. A 5xx is
		// retried; a 4xx is a real answer about the resource.
		return ae.Status >= 500
	}
	return true
}

func (c *Client) retryPolicy() RetryPolicy {
	if c.Retry.Attempts > 0 {
		return c.Retry
	}
	return DefaultRetry
}

// backoff is exponential with jitter, so several workers that lost the engine
// at the same moment do not retry in lockstep.
func backoff(p RetryPolicy, attempt int) time.Duration {
	d := p.Base << (attempt - 1)
	if p.Max > 0 && d > p.Max {
		d = p.Max
	}
	if d <= 0 {
		return 0
	}
	half := d / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

// wait sleeps for d or until ctx ends. It returns false when the caller must
// stop retrying.
func wait(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
