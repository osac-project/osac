//go:build bindlive

package suite

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"sigs.k8s.io/external-dns/endpoint"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
	"github.com/osac-project/osac/tests/contract/externalip-dns/poll"
	"github.com/osac-project/osac/tests/contract/externalip-dns/publisher"
	"github.com/osac-project/osac/tests/contract/externalip-dns/txtexpect"
)

const (
	liveZone     = "k4m7s.access.example.test"
	liveNS       = "ns1"
	liveOwner    = "fixture-publisher"
	livePrefix   = "external-dns-"
	liveIPv4     = "192.0.2.10"
	liveAlloc    = "web." + liveZone
	foreignOwner = "some-other-writer"
)

// liveFixture owns one server, one publisher and the foreign baseline for
// the whole lifecycle: the same publisher ID, registry and BIND instance
// are used from original publication through final withdrawal.
type liveFixture struct {
	server    *bind.Server
	pub       *publisher.Publisher
	collector *Collector
	foreign   []ForeignRecord
	report    *Report
}

func startFixture(t *testing.T) *liveFixture {
	t.Helper()
	ctx := t.Context()

	server, err := bind.Start(ctx, liveZone)
	if err != nil {
		t.Fatalf("start fixture server: %v", err)
	}
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Errorf("fixture server cleanup: %v", err)
		}
	})

	pub, err := publisher.New(ctx, publisher.Options{
		Zone:       liveZone,
		ServerAddr: server.Addr(),
		Key:        server.Key(),
		OwnerID:    liveOwner,
		Prefix:     livePrefix,
		Namespace:  liveNS,
	})
	if err != nil {
		t.Fatalf("build publisher: %v", err)
	}
	t.Cleanup(pub.Close)

	f := &liveFixture{
		server:    server,
		pub:       pub,
		collector: &Collector{Server: server},
		report:    NewReport(livePrefix),
	}
	f.foreign = seedForeignControls(t, ctx, server)
	return f
}

func foreignHeritage(resource string) string {
	return fmt.Sprintf("heritage=external-dns,external-dns/owner=%s,external-dns/resource=%s", foreignOwner, resource)
}

// seedForeignControls writes an unrelated A record and its ownership TXT
// markers for a different writer directly through the fixture key. The
// returned records are the baseline every checkpoint must preserve.
func seedForeignControls(t *testing.T, ctx context.Context, server *bind.Server) []ForeignRecord {
	t.Helper()
	name := "other." + liveZone
	legacy, typed, err := txtexpect.MarkerNames(name, livePrefix)
	if err != nil {
		t.Fatalf("derive foreign markers: %v", err)
	}
	resource := "service/other-ns/other-svc"
	value := foreignHeritage(resource)

	m := new(dns.Msg)
	m.SetUpdate(dns.Fqdn(liveZone))
	m.Insert([]dns.RR{
		rr(t, name+". 60 IN A 192.0.2.200"),
		rr(t, legacy+` 60 IN TXT "`+value+`"`),
		rr(t, typed+` 60 IN TXT "`+value+`"`),
	})
	if err := server.SignedUpdate(ctx, m); err != nil {
		t.Fatalf("seed foreign controls: %v", err)
	}
	return []ForeignRecord{
		{Name: name + ".", Type: dns.TypeA, Values: []string{"192.0.2.200"}},
		{Name: legacy, Type: dns.TypeTXT, Values: []string{value}},
		{Name: typed, Type: dns.TypeTXT, Values: []string{value}},
	}
}

func expectFor(t *testing.T, service string, absent bool) Expectation {
	t.Helper()
	legacy, typed, err := txtexpect.MarkerNames(liveAlloc, livePrefix)
	if err != nil {
		t.Fatalf("derive markers: %v", err)
	}
	return Expectation{
		Allocation: liveAlloc + ".",
		IPv4:       liveIPv4,
		Owner:      liveOwner,
		Service:    "service/" + liveNS + "/" + service,
		Prefix:     livePrefix,
		Markers:    []string{legacy, typed},
		Absent:     absent,
	}
}

// stage releases Services to the publisher under a bounded setup context,
// separately from any checkpoint deadline.
func (f *liveFixture) stage(t *testing.T, services ...publisher.ServiceSpec) {
	t.Helper()
	setupCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := f.pub.Feed().Stage(setupCtx, services...); err != nil {
		t.Fatalf("stage: %v", err)
	}
}

// checkpoint drives the CI polling rule for one released state: a
// 30-second monotonic deadline starts at release, each pass runs one
// reconciliation and then queries the authority directly for every
// record under the same deadline, and only a complete matching sample
// before expiry passes. The first pass's source read is validated
// against the expected feed. The stage names the lifecycle step in the
// contract report.
func (f *liveFixture) checkpoint(t *testing.T, stage string, expect Expectation, wantRead []publisher.ExpectedEndpoint) poll.Diagnostics {
	t.Helper()
	// One budget binds the polling rule, the reconciliation and every
	// direct query of this released state.
	const budget = 30 * time.Second
	deadline := time.Now().Add(budget)
	firstSeen := false
	var firstRead []*endpoint.Endpoint

	diag, err := poll.Await(t.Context(), poll.Rule{Deadline: budget, Interval: time.Second}, func(pctx context.Context) poll.Result {
		runErr := f.pub.RunOnce(deadline)
		if !firstSeen {
			firstSeen = true
			firstRead = f.pub.Feed().LastRead()
		}
		if runErr != nil {
			return poll.Result{Verdict: poll.Retry, Detail: fmt.Sprintf("reconciliation: %v", runErr), Err: runErr}
		}
		qctx, cancel := context.WithDeadline(pctx, deadline)
		defer cancel()
		sample := f.collector.Sample(qctx, expect, f.foreign)
		failures := Check(sample, expect, f.foreign)
		if len(failures) == 0 {
			return poll.Result{Verdict: poll.Match, Detail: summarizeSample(sample)}
		}
		return poll.Result{Verdict: poll.Retry, Detail: strings.Join(failures, "; ")}
	})
	if err != nil {
		t.Fatalf("checkpoint (service=%s absent=%v): %v; diagnostics: %+v", expect.Service, expect.Absent, err, diag)
	}
	if err := publisher.ValidateFirstRead(firstRead, wantRead); err != nil {
		t.Fatalf("first-pass source identity (service=%s absent=%v): %v", expect.Service, expect.Absent, err)
	}
	f.report.AddCheckpoint(fmt.Sprintf("%s: service=%s", stage, expect.Service), expect.Absent, diag)
	return diag
}

// emitReport completes the contract report after the lifecycle, logs it,
// and proves no credential material leaked into the recorded evidence.
func (f *liveFixture) emitReport(t *testing.T) {
	t.Helper()
	f.report.WithdrawalFirst = "passed"
	text := f.report.String()
	t.Logf("contract report:\n%s", text)
	secret := f.server.Key().SecretB64
	if strings.Contains(text, secret) {
		t.Fatal("credential material leaked into the report")
	}
	for i, e := range f.pub.Trace().Entries() {
		if strings.Contains(fmt.Sprint(e), secret) {
			t.Fatalf("credential material leaked into trace entry %d", i)
		}
	}
}

// verifyControl samples the foreign baseline directly after a
// checkpoint and requires every foreign record unchanged.
func (f *liveFixture) verifyControl(t *testing.T) {
	t.Helper()
	expect := expectFor(t, "svc-original", true)
	sample := f.collector.Sample(t.Context(), expect, f.foreign)
	for _, fr := range f.foreign {
		q := Question{Name: canonical(fr.Name), Type: fr.Type}
		ans, err := lookup(sample, q)
		if err != nil {
			t.Fatalf("foreign control %s: %v", q, err)
		}
		if failures := requireAuthoritative(q, ans); len(failures) != 0 {
			t.Fatalf("foreign control %s: %v", q, failures)
		}
		got := append([]string(nil), recordValues(ans, fr.Type)...)
		want := append([]string(nil), fr.Values...)
		sort.Strings(got)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			t.Fatalf("foreign control %s changed: got %v, want %v", q, got, want)
		}
	}
}

func summarizeSample(s Sample) string {
	return fmt.Sprintf("answers=%d errors=%d", len(s.Answers), len(s.Errors))
}

// requireReplacementLabels proves both ownership markers on the reused
// FQDN name the replacement Service: a predecessor label on either
// marker must fail.
func (f *liveFixture) requireReplacementLabels(t *testing.T, expect Expectation) {
	t.Helper()
	sample := f.collector.Sample(t.Context(), expect, f.foreign)
	for _, marker := range expect.Markers {
		q := Question{Name: canonical(marker), Type: dns.TypeTXT}
		ans, err := lookup(sample, q)
		if err != nil {
			t.Fatalf("marker %s: %v", marker, err)
		}
		values := recordValues(ans, dns.TypeTXT)
		if len(values) != 1 {
			t.Fatalf("marker %s: want exactly one ownership value, got %v", marker, values)
		}
		h, err := txtexpect.ParseHeritage(values[0])
		if err != nil {
			t.Fatalf("marker %s: %v", marker, err)
		}
		if h.Resource != expect.Service {
			t.Fatalf("marker %s names %q, want the replacement %q", marker, h.Resource, expect.Service)
		}
		if ns, name, ok := h.ServiceName(); !ok || ns != liveNS || name != "svc-replacement" {
			t.Fatalf("marker %s names %q, want the replacement service/%s/svc-replacement", marker, h.Resource, liveNS)
		}
	}
}

// inspectTrace proves every recorded exchange from publication through
// cleanup was an accepted update and classifies its operations: the
// lifecycle inserted the allocation A record and both ownership markers,
// the withdrawals removed exactly those records through the publisher,
// and no hand repair ever wrote to the zone.
func (f *liveFixture) inspectTrace(t *testing.T) {
	t.Helper()
	legacy, typed, err := txtexpect.MarkerNames(liveAlloc, livePrefix)
	if err != nil {
		t.Fatalf("derive markers: %v", err)
	}

	entries := f.pub.Trace().Entries()
	if len(entries) == 0 {
		t.Fatal("no recorded exchanges from publication through cleanup")
	}

	inserted := map[string]bool{}
	removed := map[string]bool{}
	for i, e := range entries {
		if e.Err != nil || e.Response == nil || e.Response.Rcode != dns.RcodeSuccess {
			t.Fatalf("exchange %d was not an accepted update: %+v", i, e)
		}
		for _, rr := range e.Request.Ns {
			h := rr.Header()
			key := strings.ToLower(dns.Fqdn(h.Name)) + "|" + dns.TypeToString[h.Rrtype]
			switch h.Class {
			case dns.ClassNONE:
				removed[key] = true
			case dns.ClassINET:
				inserted[key] = true
			}
		}
	}

	want := map[string]string{
		dns.Fqdn(liveAlloc): "A",
		legacy:              "TXT",
		typed:               "TXT",
	}
	wantKeys := make(map[string]bool, len(want))
	for name, rrtype := range want {
		key := strings.ToLower(name) + "|" + rrtype
		wantKeys[key] = true
		if !inserted[key] {
			t.Fatalf("no accepted update inserted %s %s (inserted %v)", name, rrtype, inserted)
		}
		if !removed[key] {
			t.Fatalf("no accepted update removed %s %s (removed %v)", name, rrtype, removed)
		}
	}
	// Extra ownership data fails the case: the publisher's accepted
	// writes may touch nothing but the allocation and its markers.
	for key := range inserted {
		if !wantKeys[key] {
			t.Fatalf("an accepted update inserted the unexpected record %s (all writes: %v)", key, inserted)
		}
	}
	for key := range removed {
		if !wantKeys[key] {
			t.Fatalf("an accepted update removed the unexpected record %s (all removals: %v)", key, removed)
		}
	}
}

// rejectLateSample proves a complete, matching sample whose final TXT
// query happened after the checkpoint deadline can never satisfy the
// checkpoint.
func (f *liveFixture) rejectLateSample(t *testing.T) {
	t.Helper()
	legacy, _, err := txtexpect.MarkerNames(liveAlloc, livePrefix)
	if err != nil {
		t.Fatalf("derive markers: %v", err)
	}
	const rule = 600 * time.Millisecond
	diag, awaitErr := poll.Await(t.Context(), poll.Rule{Deadline: rule, Interval: time.Second}, func(pctx context.Context) poll.Result {
		// Reconcile and query the A record inside the deadline...
		if err := f.pub.RunOnce(time.Now().Add(rule / 2)); err != nil {
			return poll.Result{Verdict: poll.Retry, Detail: fmt.Sprintf("reconciliation: %v", err), Err: err}
		}
		if _, err := f.server.Query(pctx, liveAlloc, dns.TypeA); err != nil {
			return poll.Result{Verdict: poll.Retry, Detail: err.Error(), Err: err}
		}
		// ...then delay the final TXT query past the deadline.
		time.Sleep(2 * rule)
		if _, err := f.server.Query(pctx, legacy, dns.TypeTXT); err != nil {
			return poll.Result{Verdict: poll.Retry, Detail: err.Error(), Err: err}
		}
		return poll.Result{Verdict: poll.Match, Detail: "late but complete sample"}
	})
	if awaitErr == nil {
		t.Fatal("a sample whose final TXT query happened after expiry satisfied the checkpoint")
	}
	// The rejection must come from the late complete sample, not from an
	// unrelated expiry: the pass must have produced the matching sample.
	if diag.Detail != "late but complete sample" || diag.Passes != 1 {
		t.Fatalf("late-sample fault test took the wrong path: %+v", diag)
	}
}

// TestWithdrawalFirst drives the complete withdrawal-first lifecycle
// against real authoritative BIND9: baseline, protected absence, original
// publication, observed withdrawal, same-address replacement and final
// cleanup, with the foreign control verified at every checkpoint.
func TestWithdrawalFirst(t *testing.T) {
	f := startFixture(t)

	original := publisher.ServiceSpec{
		Namespace:  liveNS,
		Name:       "svc-original",
		UID:        "uid-original",
		Allocation: "alloc-original",
	}

	// Baseline: the fresh allocation is absent and the complete foreign
	// control is present before anything is released.
	absentExpect := expectFor(t, original.Name, true)
	baseline := f.collector.Sample(t.Context(), absentExpect, f.foreign)
	if failures := Check(baseline, absentExpect, f.foreign); len(failures) != 0 {
		t.Fatalf("baseline check: %v", failures)
	}

	// Release an unannotated protected Service and require absence.
	f.stage(t, original)
	f.checkpoint(t, "protected absence", absentExpect, publisher.ExpectEndpoints(original))

	// Add the exact FQDN and IPv4. Require the original publication.
	annotated := original
	annotated.Hostname = liveAlloc
	annotated.Target = liveIPv4
	f.stage(t, annotated)
	presentExpect := expectFor(t, original.Name, false)
	f.checkpoint(t, "original publication", presentExpect, publisher.ExpectEndpoints(annotated))
	// The foreign control survived every checkpoint so far.
	f.verifyControl(t)

	// A delayed final TXT query can never satisfy a checkpoint.
	f.rejectLateSample(t)

	// Withdraw the original Service: reconcile with neither Service
	// present and require authoritative absence of the A record and
	// both markers before the replacement exists.
	f.stage(t)
	f.checkpoint(t, "withdrawal", absentExpect, publisher.ExpectEndpoints())
	f.verifyControl(t)

	// Create the replacement: the exact same FQDN, IPv4 and publisher
	// with a new allocation identity, distinct Service name and UID.
	replacement := publisher.ServiceSpec{
		Namespace:  liveNS,
		Name:       "svc-replacement",
		UID:        "uid-replacement",
		Allocation: "alloc-replacement",
		Hostname:   liveAlloc,
		Target:     liveIPv4,
	}
	f.stage(t, replacement)
	replacementExpect := expectFor(t, replacement.Name, false)
	f.checkpoint(t, "replacement", replacementExpect, publisher.ExpectEndpoints(replacement))

	// Both markers on the reused FQDN must name the replacement: a
	// predecessor label on either marker fails.
	f.requireReplacementLabels(t, replacementExpect)
	f.verifyControl(t)

	// Withdraw the replacement and require final authoritative absence
	// without any direct DNS repair.
	f.stage(t)
	f.checkpoint(t, "final cleanup", expectFor(t, replacement.Name, true), publisher.ExpectEndpoints())
	f.verifyControl(t)

	// Inspect the accepted UPDATE operations from publication through
	// cleanup: inserts for the allocation and both markers, removals for
	// exactly those records, and nothing failed or repaired by hand.
	f.inspectTrace(t)

	// Report the full contract evidence and prove no credentials leaked.
	f.emitReport(t)
}
