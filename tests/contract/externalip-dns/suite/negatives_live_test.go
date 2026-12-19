//go:build bindlive

package suite

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
	"github.com/osac-project/osac/tests/contract/externalip-dns/poll"
	"github.com/osac-project/osac/tests/contract/externalip-dns/publisher"
	"github.com/osac-project/osac/tests/contract/externalip-dns/txtexpect"
)

// publishOriginal stages and publishes one allocation with a single
// reconciliation pass and verifies the healthy state before any fault
// is introduced.
func publishOriginal(t *testing.T, f *liveFixture) Expectation {
	t.Helper()
	svc := publisher.ServiceSpec{
		Namespace:  liveNS,
		Name:       "svc-original",
		UID:        "uid-original",
		Allocation: "alloc-original",
		Hostname:   liveAlloc,
		Target:     liveIPv4,
	}
	f.stage(t, svc)
	rctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := f.pub.RunOnce(rctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	expect := expectFor(t, svc.Name, false)
	sample := f.collector.Sample(t.Context(), expect, f.foreign)
	if failures := Check(sample, expect, f.foreign); len(failures) != 0 {
		t.Fatalf("publication not healthy before the fault: %v", failures)
	}
	return expect
}

// TestRejectedStates proves the checker rejects precisely the states the
// contract forbids, in separate disposable runs: a corrupted owner, a
// removed marker, a shortened deadline that expires, and a responder
// without authority. None of these runs repairs the zone afterwards.
func TestRejectedStates(t *testing.T) {
	t.Run("corrupted owner", func(t *testing.T) { rejectCorruptedOwner(t) })
	t.Run("removed marker", func(t *testing.T) { rejectRemovedMarker(t) })
	t.Run("forced expiry", func(t *testing.T) { rejectForcedExpiry(t) })
	t.Run("stalled marker query", func(t *testing.T) { rejectStalledMarkerQuery(t) })
	t.Run("non-authoritative absence", func(t *testing.T) { rejectNonAuthoritativeAbsence(t) })
}

// rejectCorruptedOwner rewrites one marker's owner to an intruder while
// reconciliation is paused, samples immediately and requires the precise
// rejection before any repair could run.
func rejectCorruptedOwner(t *testing.T) {
	f := startFixture(t)
	expect := publishOriginal(t, f)
	legacy := expect.Markers[0]

	value := fmt.Sprintf("heritage=external-dns,external-dns/owner=intruder,external-dns/resource=%s", expect.Service)
	m := new(dns.Msg)
	m.SetUpdate(dns.Fqdn(liveZone))
	m.RemoveRRset([]dns.RR{rr(t, legacy+` 60 IN TXT "placeholder"`)})
	m.Insert([]dns.RR{rr(t, legacy+` 60 IN TXT "`+value+`"`)})
	if err := f.server.SignedUpdate(t.Context(), m); err != nil {
		t.Fatalf("corrupt owner: %v", err)
	}

	sample := f.collector.Sample(t.Context(), expect, f.foreign)
	failures := Check(sample, expect, f.foreign)
	precise := false
	for _, failure := range failures {
		if strings.Contains(failure, legacy) && strings.Contains(failure, `owner "intruder"`) {
			precise = true
		}
	}
	if !precise {
		t.Fatalf("corrupted owner not rejected precisely (want the %s marker naming the intruder owner): %v", legacy, failures)
	}
}

// rejectRemovedMarker deletes one ownership marker's RRset while
// reconciliation is paused, samples immediately and requires the precise
// rejection before any repair could run.
func rejectRemovedMarker(t *testing.T) {
	f := startFixture(t)
	expect := publishOriginal(t, f)
	typed := expect.Markers[1]

	m := new(dns.Msg)
	m.SetUpdate(dns.Fqdn(liveZone))
	m.RemoveRRset([]dns.RR{rr(t, typed+` 60 IN TXT "placeholder"`)})
	if err := f.server.SignedUpdate(t.Context(), m); err != nil {
		t.Fatalf("remove marker: %v", err)
	}

	sample := f.collector.Sample(t.Context(), expect, f.foreign)
	failures := Check(sample, expect, f.foreign)
	precise := false
	for _, failure := range failures {
		if strings.Contains(failure, typed) {
			precise = true
		}
	}
	if !precise {
		t.Fatalf("removed marker not rejected precisely (want %s named): %v", typed, failures)
	}
}

// rejectForcedExpiry drives a checkpoint whose expectation cannot be
// satisfied under a deliberately shortened deadline, and requires the
// expiry to carry actionable diagnostics: pass count, elapsed time and
// the last failure reasons.
func rejectForcedExpiry(t *testing.T) {
	f := startFixture(t)
	expect := publishOriginal(t, f)

	wrong := expect
	wrong.IPv4 = "192.0.2.99"

	// Establish one complete wrong-IPv4 sample first, so the expiry
	// diagnostics below never depend on a deadline-truncated pass.
	ectx, ecancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer ecancel()
	if err := f.pub.RunOnce(ectx); err != nil {
		t.Fatalf("establish wrong-IPv4 sample: %v", err)
	}
	sample := f.collector.Sample(t.Context(), wrong, f.foreign)
	failures := Check(sample, wrong, f.foreign)
	established := strings.Join(failures, "; ")
	if !strings.Contains(established, wrong.IPv4) {
		t.Fatalf("the wrong-IPv4 expectation did not produce its mismatch: %q", established)
	}

	const budget = 500 * time.Millisecond
	diag, err := poll.Await(t.Context(), poll.Rule{Deadline: budget, Interval: 100 * time.Millisecond}, func(pctx context.Context) poll.Result {
		if err := f.pub.RunOnce(pctx); err != nil {
			return poll.Result{Verdict: poll.Retry, Detail: err.Error(), Err: err}
		}
		sample := f.collector.Sample(pctx, wrong, f.foreign)
		failures := Check(sample, wrong, f.foreign)
		return poll.Result{Verdict: poll.Retry, Detail: strings.Join(failures, "; ")}
	})
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("shortened deadline did not expire: %v", err)
	}
	if diag.Passes < 1 {
		t.Fatalf("no passes recorded in diagnostics: %+v", diag)
	}
	if diag.Elapsed < budget {
		t.Fatalf("elapsed %s is shorter than the budget %s", diag.Elapsed, budget)
	}
	if diag.Detail == "" {
		t.Fatal("diagnostics lack the last pass's failure reasons")
	}
}

// stalledMarkerQuerier stalls one question until its context deadline,
// recording when it started, how much of the budget it received and the
// deadline its context carried.
type stalledMarkerQuerier struct {
	inner      Querier
	name       string
	qtype      uint16
	started    chan time.Time
	budgetUsed chan time.Duration
	deadlines  chan time.Time
}

func (q *stalledMarkerQuerier) Query(ctx context.Context, name string, qtype uint16) (*bind.Answer, error) {
	if strings.EqualFold(dns.Fqdn(name), q.name) && qtype == q.qtype {
		d, ok := ctx.Deadline()
		if !ok {
			// Deadline propagation itself broke; fail immediately
			// instead of waiting indefinitely for a cancellation
			// that a deadline-less context never delivers.
			return nil, fmt.Errorf("stalled query for %s carries no deadline", name)
		}
		start := time.Now()
		select {
		case q.started <- start:
		default:
		}
		select {
		case q.deadlines <- d:
		default:
		}
		// Block until the checkpoint's own deadline cancels the query.
		<-ctx.Done()
		select {
		case q.budgetUsed <- time.Since(start):
		default:
		}
		return nil, ctx.Err()
	}
	return q.inner.Query(ctx, name, qtype)
}

// rejectStalledMarkerQuery proves the checkpoint's single deadline
// binds every direct query: a required marker TXT query that stalls
// receives only the remaining budget, the checkpoint expires without
// accepting a late match, and the failure record retains the A and
// answering-marker values alongside the stalled query's error.
func rejectStalledMarkerQuery(t *testing.T) {
	f := startFixture(t)
	expect := publishOriginal(t, f)
	typed := expect.Markers[1]

	q := &stalledMarkerQuerier{
		inner:      f.collector.Server,
		name:       typed,
		qtype:      dns.TypeTXT,
		started:    make(chan time.Time, 4),
		budgetUsed: make(chan time.Duration, 4),
		deadlines:  make(chan time.Time, 4),
	}
	f.collector.Server = q

	const budget = 500 * time.Millisecond
	diag, observations, err := f.runCheckpoint(t, "stalled marker", expect, nil, budget)
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("checkpoint with a stalled marker query did not expire: %v", err)
	}
	// Observe non-blockingly: if reconciliation failed before Sample
	// ran, the checkpoint still expires correctly, and a missing
	// observation must fail the test with a diagnostic instead of
	// hanging until the suite timeout.
	var startedAt time.Time
	select {
	case startedAt = <-q.started:
	default:
		t.Fatalf("the stalled marker query never started; last observations:\n%s", observations)
	}
	var queryDeadline time.Time
	select {
	case queryDeadline = <-q.deadlines:
	default:
		t.Fatalf("the stalled marker query never recorded a deadline; last observations:\n%s", observations)
	}
	var used time.Duration
	select {
	case used = <-q.budgetUsed:
	default:
		t.Fatalf("the stalled marker query never reported its budget use; last observations:\n%s", observations)
	}
	// One absolute cutoff reached all three paths: the loop's deadline,
	// the reconciliation's trace deadline and the queries' context
	// deadline are the same instant.
	traceDeadline := f.pub.Trace().Deadline()
	if !queryDeadline.Equal(diag.Deadline) || !traceDeadline.Equal(diag.Deadline) {
		t.Fatalf("deadlines diverge: loop=%v trace=%v query=%v",
			diag.Deadline, traceDeadline, queryDeadline)
	}
	// The stalled query received exactly the budget remaining when it
	// started — not the full checkpoint budget, since reconciliation
	// and the earlier queries consumed part of it, and never the
	// authority's own query timeout.
	remaining := queryDeadline.Sub(startedAt)
	if used > remaining+100*time.Millisecond {
		t.Fatalf("stalled query outlived its remaining budget: used=%s remaining=%s", used, remaining)
	}
	if used < remaining-200*time.Millisecond {
		t.Fatalf("stalled query was cut short of its remaining budget: used=%s remaining=%s", used, remaining)
	}
	if diag.Passes < 1 {
		t.Fatalf("no passes recorded in diagnostics: %+v", diag)
	}
	// The timeout evidence keeps every observation: the answering A and
	// legacy-marker values, plus the stalled query's deadline error.
	legacyValue := fmt.Sprintf("heritage=external-dns,external-dns/owner=%s,external-dns/resource=%s", liveOwner, expect.Service)
	for _, want := range []string{liveIPv4, legacyValue, typed, "context deadline exceeded"} {
		if !strings.Contains(observations, want) {
			t.Fatalf("timeout evidence lost an observation (want %q):\n%s", want, observations)
		}
	}
	// The rendered failure output carries elapsed time, pass count and
	// every observation — not just the error.
	rendered := f.report.String()
	for _, want := range []string{"pass(es) in", liveIPv4, legacyValue, "context deadline exceeded"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered failure output lost evidence (want %q):\n%s", want, rendered)
		}
	}
	// The failed checkpoint is recorded in the contract report with its
	// evidence before the test failed the checkpoint.
	last := f.report.Checkpoints[len(f.report.Checkpoints)-1]
	if last.Err == nil || last.Passes < 1 || last.Elapsed < budget {
		t.Fatalf("report record for the failed checkpoint is incomplete: %+v", last)
	}
}

// stubQuerier adapts a raw DNS responder to the collector's Querier.
type stubQuerier struct {
	addr string
}

func (s stubQuerier) Query(ctx context.Context, name string, qtype uint16) (*bind.Answer, error) {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	m.RecursionDesired = false
	c := &dns.Client{Net: "udp", Timeout: 2 * time.Second}
	resp, _, err := c.ExchangeContext(ctx, m, s.addr)
	if err != nil {
		return nil, err
	}
	return &bind.Answer{
		Name:          resp.Question[0].Name,
		Type:          qtype,
		Authoritative: resp.Authoritative,
		Truncated:     resp.Truncated,
		Rcode:         resp.Rcode,
		Answer:        resp.Answer,
		Authority:     resp.Ns,
	}, nil
}

// newNonAuthoritativeResponder runs a UDP DNS responder that answers
// NXDOMAIN without the AA bit. Handler and serving errors are recorded
// and reported at cleanup, so a broken responder cannot pass silently.
func newNonAuthoritativeResponder(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var handlerErr error
	var handlerMu sync.Mutex
	var serveErr error
	serveDone := make(chan struct{})
	server := &dns.Server{
		PacketConn: pc,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(r)
			m.Authoritative = false
			m.Rcode = dns.RcodeNameError
			if err := w.WriteMsg(m); err != nil {
				handlerMu.Lock()
				handlerErr = err
				handlerMu.Unlock()
			}
		}),
	}
	go func() {
		defer close(serveDone)
		serveErr = server.ActivateAndServe()
	}()
	t.Cleanup(func() {
		if err := server.Shutdown(); err != nil {
			t.Errorf("responder shutdown: %v", err)
		}
		<-serveDone
		handlerMu.Lock()
		defer handlerMu.Unlock()
		if handlerErr != nil {
			t.Errorf("responder handler: %v", handlerErr)
		}
		if serveErr != nil {
			t.Errorf("responder serve: %v", serveErr)
		}
	})
	return pc.LocalAddr().String()
}

// rejectNonAuthoritativeAbsence proves a responder without the AA bit can
// never satisfy an absence checkpoint, whatever its response code: all
// three negatives must be rejected as non-authoritative.
func rejectNonAuthoritativeAbsence(t *testing.T) {
	addr := newNonAuthoritativeResponder(t)
	collector := &Collector{Server: stubQuerier{addr: addr}}
	legacy, typed, err := txtexpect.MarkerNames(liveAlloc, livePrefix)
	if err != nil {
		t.Fatalf("derive markers: %v", err)
	}
	expect := Expectation{
		Allocation: liveAlloc + ".",
		Absent:     true,
		Markers:    []string{legacy, typed},
	}

	sample := collector.Sample(t.Context(), expect, nil)
	failures := Check(sample, expect, nil)
	if len(failures) != 3 {
		t.Fatalf("want all three negatives rejected, got %d failures: %v", len(failures), failures)
	}
	for _, failure := range failures {
		if !strings.Contains(failure, "not authoritative") {
			t.Fatalf("rejection is not the authority failure: %q", failure)
		}
	}
}
