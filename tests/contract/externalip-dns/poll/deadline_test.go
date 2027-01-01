package poll

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type fakeTimer struct {
	deadline time.Time
	ch       chan time.Time
}

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

func newFakeClock() *fakeClock {
	// Anchored at the real wall clock so the single deadline instant is
	// a valid wall-clock context deadline as well as a fake-time cutoff.
	return &fakeClock{now: time.Now()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{deadline: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	return t.ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	var pending []*fakeTimer
	for _, t := range c.timers {
		if !c.now.Before(t.deadline) {
			t.ch <- c.now
		} else {
			pending = append(pending, t)
		}
	}
	c.timers = pending
}

// pendingTimers reports how many timers are registered and unfired.
func (c *fakeClock) pendingTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

func TestAwaitImmediateSuccess(t *testing.T) {
	clock := newFakeClock()
	calls := 0
	diag, err := Await(context.Background(), Rule{
		Deadline: 30 * time.Second,
		Interval: time.Second,
		Clock:    clock,
	}, func(ctx context.Context) Result {
		calls++
		return Result{Verdict: Match, Detail: "complete sample"}
	})
	if err != nil {
		t.Fatalf("Await: %v", err)
	}
	if calls != 1 {
		t.Errorf("want exactly one pass, got %d", calls)
	}
	if diag.Passes != 1 || diag.Detail != "complete sample" {
		t.Errorf("diagnostics: %+v", diag)
	}
}

func TestAwaitNeverMergesPasses(t *testing.T) {
	clock := newFakeClock()
	// Two partial passes that would only pass if combined. Each pass
	// sees only its own half, so the checkpoint can never succeed.
	halves := [][]string{{"a-record only"}, {"markers only"}}
	i := 0
	done := make(chan struct{})
	var diag Diagnostics
	var err error
	go func() {
		defer close(done)
		diag, err = Await(context.Background(), Rule{
			Deadline: 30 * time.Second,
			Interval: time.Second,
			Clock:    clock,
		}, func(ctx context.Context) Result {
			defer func() { i++ }()
			return Result{Verdict: Retry, Detail: halves[i%2][0]}
		})
	}()
	// Advance the fake clock continuously in small steps until the
	// deadline expires; registered timers always fire promptly.
	if !drainClock(t, clock, done, 60*time.Second) {
		t.Fatal("Await did not terminate")
	}
	if err == nil {
		t.Fatal("combined-in-imagination passes must not succeed")
	}
	if diag.Passes < 2 {
		t.Fatalf("want at least two passes, got %d", diag.Passes)
	}
	// The last pass's observations are preserved; earlier ones are gone.
	if diag.Detail != halves[(diag.Passes-1)%2][0] {
		t.Errorf("diagnostics must hold only the last pass, got %q", diag.Detail)
	}
}

// drainClock advances the fake clock until done closes or the real-time
// cap elapses. It reports whether done closed. Fake time advances only
// while the worker has a timer pending, so time cannot expire while the
// worker is between timers; the cap is checked idempotently so no
// consumed signal can lose it.
func drainClock(t *testing.T, clock *fakeClock, done chan struct{}, cap time.Duration) bool {
	t.Helper()
	expiry := time.Now().Add(cap)
	overCap := func() bool { return !time.Now().Before(expiry) }
	for {
		select {
		case <-done:
			return true
		default:
		}
		for clock.pendingTimers() == 0 {
			select {
			case <-done:
				return true
			default:
			}
			if overCap() {
				return false
			}
			time.Sleep(time.Millisecond)
		}
		if overCap() {
			return false
		}
		clock.Advance(100 * time.Millisecond)
		time.Sleep(time.Millisecond)
	}
}

func TestAwaitCancellation(t *testing.T) {
	clock := newFakeClock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		diag, err := Await(ctx, Rule{
			Deadline: 30 * time.Second,
			Interval: time.Hour,
			Clock:    clock,
		}, func(ctx context.Context) Result {
			return Result{Verdict: Retry}
		})
		if err != context.Canceled {
			t.Errorf("want context.Canceled, got %v", err)
		}
		// The canceled wait counts toward the elapsed time, so a
		// cancellation long after the last pass still reports it.
		if diag.Elapsed < 10*time.Millisecond {
			t.Errorf("canceled wait missing from elapsed time: %s", diag.Elapsed)
		}
	}()
	// Wait until Await has registered its interval timer — the first
	// pass is done and the loop is in its wait — before advancing fake
	// time and canceling, so the elapsed time is deterministic.
	for clock.pendingTimers() == 0 {
		select {
		case <-done:
			t.Fatal("Await ended before its wait started")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	clock.Advance(200 * time.Millisecond)
	cancel()
	<-done
}

func TestAwaitExpiryDuringPass(t *testing.T) {
	clock := newFakeClock()
	gate := make(chan struct{})
	started := make(chan struct{})
	done := make(chan struct{})
	var diag Diagnostics
	var err error
	go func() {
		defer close(done)
		diag, err = Await(context.Background(), Rule{
			Deadline: 30 * time.Second,
			Interval: time.Second,
			Clock:    clock,
		}, func(ctx context.Context) Result {
			close(started)
			<-gate
			// A late success: the pass reports Match after the deadline.
			return Result{Verdict: Match, Detail: "late"}
		})
	}()
	<-started
	clock.Advance(45 * time.Second)
	close(gate)
	<-done
	if err == nil {
		t.Fatal("late Match after expiry must be rejected")
	}
	if diag.Detail != "late" {
		t.Errorf("diagnostics must preserve the rejected observation, got %q", diag.Detail)
	}
	if diag.Elapsed < 45*time.Second {
		t.Errorf("elapsed %s must reflect the expired deadline", diag.Elapsed)
	}
}

func TestAwaitExpiryBetweenPasses(t *testing.T) {
	clock := newFakeClock()
	passes := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := Await(context.Background(), Rule{
			Deadline: 30 * time.Second,
			Interval: 10 * time.Second,
			Clock:    clock,
		}, func(ctx context.Context) Result {
			passes++
			return Result{Verdict: Retry, Detail: fmt.Sprintf("pass %d", passes)}
		})
		if err == nil {
			t.Error("expected deadline expiry error")
		}
	}()
	// Drive the clock forward until the deadline expires between passes.
	if !drainClock(t, clock, done, 60*time.Second) {
		t.Fatal("Await did not terminate")
	}
	if passes < 2 || passes > 5 {
		t.Errorf("want 2-5 serial passes before expiry, got %d", passes)
	}
}

func TestAwaitFatal(t *testing.T) {
	clock := newFakeClock()
	boom := fmt.Errorf("publisher cannot run")
	var passCtx context.Context
	diag, err := Await(context.Background(), Rule{
		Deadline: 30 * time.Second,
		Interval: time.Second,
		Clock:    clock,
	}, func(ctx context.Context) Result {
		passCtx = ctx
		return Result{Verdict: Fatal, Err: boom}
	})
	if err == nil {
		t.Fatal("Fatal verdict must stop the loop with an error")
	}
	if diag.Passes != 1 || diag.Err != boom {
		t.Errorf("diagnostics: %+v", diag)
	}
	// The pass context must be canceled once the checkpoint ends.
	if passCtx == nil {
		t.Fatal("pass context was never captured")
	}
	select {
	case <-passCtx.Done():
	default:
		t.Fatal("pass context still live after Await returned")
	}
}

func TestAwaitWaitBoundedByDeadline(t *testing.T) {
	// An interval longer than the deadline must be clamped to the
	// remaining time: expiry after one pass, not an hour-long wait.
	clock := newFakeClock()
	done := make(chan struct{})
	var diag Diagnostics
	var err error
	go func() {
		defer close(done)
		diag, err = Await(context.Background(), Rule{
			Deadline: 30 * time.Second,
			Interval: time.Hour,
			Clock:    clock,
		}, func(ctx context.Context) Result {
			return Result{Verdict: Retry}
		})
	}()
	if !drainClock(t, clock, done, 60*time.Second) {
		t.Fatal("Await did not terminate")
	}
	if err == nil {
		t.Fatal("expected deadline expiry error")
	}
	if diag.Passes != 1 {
		t.Errorf("want exactly one pass, got %d", diag.Passes)
	}
	if diag.Elapsed < 30*time.Second {
		t.Errorf("elapsed %s must reflect the expiry check", diag.Elapsed)
	}
}

func TestAwaitSerialPasses(t *testing.T) {
	clock := newFakeClock()
	var mu sync.Mutex
	active, maxActive := 0, 0
	done := make(chan struct{})
	var passes int
	go func() {
		defer close(done)
		_, err := Await(context.Background(), Rule{
			Deadline: 30 * time.Second,
			Interval: time.Second,
			Clock:    clock,
		}, func(ctx context.Context) Result {
			mu.Lock()
			passes++
			active++
			if active > maxActive {
				maxActive = active
			}
			mu.Unlock()
			defer func() {
				mu.Lock()
				active--
				mu.Unlock()
			}()
			// Burn a little real time so an overlapping implementation would
			// trip the concurrency check.
			time.Sleep(5 * time.Millisecond)
			return Result{Verdict: Retry}
		})
		if err == nil {
			t.Error("expected expiry error")
		}
	}()
	// Advance the clock continuously until the deadline expires.
	if !drainClock(t, clock, done, 60*time.Second) {
		t.Fatal("Await did not terminate")
	}
	mu.Lock()
	defer mu.Unlock()
	if maxActive != 1 {
		t.Fatalf("maximum concurrency %d, want 1", maxActive)
	}
}
