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
	if err := f.pub.RunOnce(time.Now().Add(30 * time.Second)); err != nil {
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
	if err := f.pub.RunOnce(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatalf("establish wrong-IPv4 sample: %v", err)
	}
	sample := f.collector.Sample(t.Context(), wrong, f.foreign)
	failures := Check(sample, wrong, f.foreign)
	established := strings.Join(failures, "; ")
	if !strings.Contains(established, wrong.IPv4) {
		t.Fatalf("the wrong-IPv4 expectation did not produce its mismatch: %q", established)
	}

	const budget = 500 * time.Millisecond
	deadline := time.Now().Add(budget)
	diag, err := poll.Await(t.Context(), poll.Rule{Deadline: budget, Interval: 100 * time.Millisecond}, func(pctx context.Context) poll.Result {
		if err := f.pub.RunOnce(deadline); err != nil {
			return poll.Result{Verdict: poll.Retry, Detail: err.Error(), Err: err}
		}
		qctx, cancel := context.WithDeadline(pctx, deadline)
		defer cancel()
		sample := f.collector.Sample(qctx, wrong, f.foreign)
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
