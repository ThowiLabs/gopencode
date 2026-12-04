// Retry policy for streaming chat completions, mirroring
// opencode's packages/core/src/model-retry.ts.
//
// A failed attempt is retried from scratch (a new POST, a new
// stream); failed attempts never contribute to the returned
// output. Which failures retry is decided by the classification
// in errors.go (ProviderError.Retryable); this file decides how
// long to wait between attempts:
//
//   - Exponential backoff from 2 s, capped at 10 s per gap, for
//     up to 10 retries: 2, 4, 8, then 10 × 7 — about 84 s of
//     waiting when every attempt fails. Each gap carries jitter
//     (up to +20%, like opencode's jittered schedule).
//   - With NoRetryBackoff the gap is 0 instead: retries happen
//     at once, with no wait, and a provider Retry-After is
//     ignored — for environments with no time to wait.
//   - A provider-requested delay (Retry-After) raises the gap,
//     still capped at 15 minutes, so a hostile or buggy
//     retry-after cannot stall a call for hours.
//
// Deliberate deviation: opencode retries DNS-style unreachable
// failures on a separate budget (up to an hour, gaps capped at
// 30 s), because a network outage usually outlasts the general
// allowance. gopencode retries those on the same 10-retry budget
// for now; the longer budget is a follow-up if a flaky link
// proves it necessary.
package openai

import (
	"math/rand/v2"
	"time"
)

// Retry defaults, from opencode's model-retry.ts.
const (
	// DefaultMaxRetries is the number of retries after the first
	// attempt (10 retries = 11 attempts in total).
	DefaultMaxRetries = 10
	// DefaultRetryBaseDelay is the first backoff gap.
	DefaultRetryBaseDelay = 2 * time.Second
	// DefaultRetryMaxDelay caps one backoff gap.
	DefaultRetryMaxDelay = 10 * time.Second
	// MaxRetryAfter caps a provider-requested Retry-After delay
	// (opencode's RETRY_AFTER_MAX, 15 minutes).
	MaxRetryAfter = 15 * time.Minute
)

// RetryEvent is published on Client.OnRetry before each retry, so
// the agent loop can show it (the TUI's "Retrying in Ns
// (attempt N)…" busy line reads the same numbers from
// Session.busyRetryAt / busyRetryAttempt). Attempt is the
// 1-based number of the attempt that just failed; the next
// attempt starts at RetryAt, Delay from now. Err is the
// classified failure that caused the retry.
type RetryEvent struct {
	Attempt int
	Delay   time.Duration
	RetryAt time.Time
	Err     error
}

// retryPolicy is the resolved retry configuration of one Client
// (zero values already replaced by the defaults above).
type retryPolicy struct {
	maxRetries int
	baseDelay  time.Duration
	maxDelay   time.Duration
	// noBackoff is Client.NoRetryBackoff: every gap is 0.
	noBackoff bool
}

// resolveRetryPolicy fills in opencode's defaults for the zero
// fields. A negative MaxRetries disables retries.
func (c *Client) resolveRetryPolicy() retryPolicy {
	p := retryPolicy{
		maxRetries: DefaultMaxRetries,
		baseDelay:  DefaultRetryBaseDelay,
		maxDelay:   DefaultRetryMaxDelay,
		noBackoff:  c.NoRetryBackoff,
	}
	if c.MaxRetries != 0 {
		p.maxRetries = c.MaxRetries
	}
	if c.RetryBaseDelay > 0 {
		p.baseDelay = c.RetryBaseDelay
	}
	if c.RetryMaxDelay > 0 {
		p.maxDelay = c.RetryMaxDelay
	}
	return p
}

// delay is the wait before retry number attempt (0-based: the
// first retry waits the base delay). The gap doubles each time
// up to the cap, carries up to +20% jitter, and never goes below
// a provider-requested Retry-After (capped at MaxRetryAfter).
func (p retryPolicy) delay(attempt int, retryAfter time.Duration) time.Duration {
	// No backoff: no wait at all, however many attempts have
	// failed and whatever the provider asked for.
	if p.noBackoff {
		return 0
	}
	d := p.baseDelay
	for i := 0; i < attempt; i++ {
		d *= 2
		if d >= p.maxDelay {
			d = p.maxDelay
			break
		}
	}
	if d > p.maxDelay {
		d = p.maxDelay
	}
	// Jitter, like opencode's Schedule.jittered: the gap grows
	// by a random factor up to 1.2, so ten clients rate-limited
	// at once do not retry in lockstep.
	d = time.Duration(float64(d) * (1 + rand.Float64()*0.2))
	if retryAfter > 0 {
		if retryAfter > MaxRetryAfter {
			retryAfter = MaxRetryAfter
		}
		if retryAfter > d {
			d = retryAfter
		}
	}
	return d
}
