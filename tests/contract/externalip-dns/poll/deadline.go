// Package poll implements the contract suite's checkpoint polling rule:
// one serial loop bounded by a monotonic deadline started at state
// release. The package is independent of Kubernetes and the publisher.
package poll

import (
	"context"
	"fmt"
	"time"
)

// Verdict is a pass's outcome for the checkpoint.
type Verdict int

const (
	// Match means this pass's complete sample satisfies the checkpoint.
	Match Verdict = iota
	// Retry means the sample was incomplete; try again after the interval.
	Retry
	// Fatal means the checkpoint can never pass; stop immediately.
	Fatal
)

// Result is one pass's outcome and the pass's own latest observations.
// Observations are never merged across passes.
type Result struct {
	Verdict Verdict
	Detail  string
	Err     error
}

// Rule holds the polling-rule parameters. Zero values default to the
// contract's 30-second deadline and one-second interval.
type Rule struct {
	Deadline time.Duration
	Interval time.Duration
	Clock    Clock
}

// DefaultRule returns the contract's polling rule: a 30-second monotonic
// deadline with one-second resampling.
func DefaultRule() Rule {
	return Rule{Deadline: 30 * time.Second, Interval: time.Second}
}

// Clock abstracts the passage of time so the loop can be tested with an
// injected clock.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock is the wall-clock implementation used in production.
type RealClock struct{}

func (RealClock) Now() time.Time                         { return time.Now() }
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Diagnostics are preserved on failure: the checkpoint's absolute
// deadline, elapsed time, pass count, and the last pass's observations
// and errors.
type Diagnostics struct {
	Deadline time.Time
	Elapsed  time.Duration
	Passes   int
	Detail   string
	Err      error
}

// Await drives one checkpoint. It runs a pass immediately and, while the
// verdict is Retry, waits Interval — bounded by the remaining deadline —
// and runs the next pass serially. The pass receives a context whose
// deadline is the checkpoint's own, so reconciliation and queries inside
// the pass are bounded by the same instant the loop enforces. It returns
// nil error only when a complete pass reports Match strictly before the
// deadline. Results at or after the deadline are rejected, passes never
// overlap, and observations from different passes are never merged. A
// Match that completes before the deadline is accepted even if the
// caller canceled meanwhile; cancellation while the loop waits returns
// the context error.
func Await(ctx context.Context, rule Rule, pass Pass) (Diagnostics, error) {
	defaults := DefaultRule()
	if rule.Deadline <= 0 {
		rule.Deadline = defaults.Deadline
	}
	if rule.Interval <= 0 {
		rule.Interval = defaults.Interval
	}
	clock := rule.Clock
	if clock == nil {
		clock = RealClock{}
	}

	start := clock.Now()
	deadline := start.Add(rule.Deadline)
	// One instant anchors the whole checkpoint: the loop's clock checks
	// and the pass context share it, so reconciliation and every query
	// are bounded by the same cutoff the loop enforces.
	pctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	var diag Diagnostics
	diag.Deadline = deadline
	for first := true; ; first = false {
		if !first {
			remaining := deadline.Sub(clock.Now())
			if remaining <= 0 {
				diag.Elapsed = clock.Now().Sub(start)
				return diag, expiredErr(diag.Passes)
			}
			wait := rule.Interval
			if remaining < wait {
				wait = remaining
			}
			select {
			case <-ctx.Done():
				// Include the canceled wait in the elapsed time; the
				// previous pass's Detail and Err stay untouched.
				diag.Elapsed = clock.Now().Sub(start)
				return diag, ctx.Err()
			case <-clock.After(wait):
			}
			if !clock.Now().Before(deadline) {
				diag.Elapsed = clock.Now().Sub(start)
				return diag, expiredErr(diag.Passes)
			}
		}

		diag.Passes++
		res := pass(pctx)
		diag.Detail = res.Detail
		diag.Err = res.Err
		now := clock.Now()
		diag.Elapsed = now.Sub(start)

		switch res.Verdict {
		case Fatal:
			return diag, fmt.Errorf("checkpoint failed fatally: %w", res.Err)
		case Match:
			if now.Before(deadline) {
				return diag, nil
			}
			// A late success is not a pass.
			return diag, expiredErr(diag.Passes)
		}
		if !now.Before(deadline) {
			return diag, expiredErr(diag.Passes)
		}
		if err := ctx.Err(); err != nil {
			return diag, err
		}
	}
}

// Pass runs exactly one bounded attempt. It receives a context whose
// deadline is the checkpoint's deadline; the same context is canceled
// when the checkpoint ends.
type Pass func(ctx context.Context) Result

func expiredErr(passes int) error {
	return fmt.Errorf("checkpoint deadline exceeded after %d passes", passes)
}
