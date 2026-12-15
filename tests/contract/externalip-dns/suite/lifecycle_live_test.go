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
	diag, observations, err := f.runCheckpoint(t, stage, expect, wantRead, 30*time.Second)
	if err != nil {
		// Emit the failed checkpoint through the reporting path before
		// failing — without marking the lifecycle passed — so the
		// failure output carries the full evidence.
		t.Logf("contract report (checkpoint failed):\n%s", f.report.String())
		t.Fatalf("checkpoint (service=%s absent=%v): %v; last observations:\n%s",
			expect.Service, expect.Absent, err, observations)
	}
	return diag
}

// runCheckpoint drives one released state under an explicit budget and
// returns the polling diagnostics, the final pass's per-question
// observations and the failure, if any. One deadline instant — computed
// by the polling loop at release — binds the reconciliation and every
// direct query through the pass context. On failure the failed
// checkpoint's evidence — observations, pass count and elapsed time —
// is recorded in the contract report before the error is returned, so
// timeouts keep their A/TXT answers and query errors.
func (f *liveFixture) runCheckpoint(t *testing.T, stage string, expect Expectation, wantRead []publisher.ExpectedEndpoint, budget time.Duration) (poll.Diagnostics, string, error) {
	t.Helper()
	label := fmt.Sprintf("%s: service=%s", stage, expect.Service)
	firstSeen := false
	var firstRead []*endpoint.Endpoint
	var lastSample Sample

	diag, err := poll.Await(t.Context(), poll.Rule{Deadline: budget, Interval: time.Second}, func(pctx context.Context) poll.Result {
		runErr := f.pub.RunOnce(pctx)
		if !firstSeen {
			firstSeen = true
			firstRead = f.pub.Feed().LastRead()
		}
		if runErr != nil {
			return poll.Result{Verdict: poll.Retry, Detail: fmt.Sprintf("reconciliation: %v", runErr), Err: runErr}
		}
		// The pass context already carries the checkpoint's one
		// deadline; every query is bounded by it.
		sample := f.collector.Sample(pctx, expect, f.foreign)
		lastSample = sample
		failures := Check(sample, expect, f.foreign)
		if len(failures) == 0 {
			return poll.Result{Verdict: poll.Match, Detail: summarizeSample(sample)}
		}
		return poll.Result{Verdict: poll.Retry, Detail: strings.Join(failures, "; ")}
	})
	observations := describeSample(lastSample, expect, f.foreign)
	if err != nil {
		f.report.AddCheckpoint(label, expect.Absent, poll.Diagnostics{
			Deadline: diag.Deadline,
			Passes:   diag.Passes,
			Elapsed:  diag.Elapsed,
			Detail:   observations,
			Err:      err,
		})
		return diag, observations, fmt.Errorf("checkpoint (%s): %w", label, err)
	}
	if err := publisher.ValidateFirstRead(firstRead, wantRead); err != nil {
		f.report.AddCheckpoint(label, expect.Absent, poll.Diagnostics{
			Deadline: diag.Deadline,
			Passes:   diag.Passes,
			Elapsed:  diag.Elapsed,
			Detail:   observations,
			Err:      err,
		})
		return diag, observations, fmt.Errorf("first-pass source identity (%s): %w", label, err)
	}
	f.report.AddCheckpoint(label, expect.Absent, diag)
	return diag, observations, nil
}

// describeSample renders every question's latest observation
// independently of comparison outcomes: its response code and record
// values, or the query error.
func describeSample(s Sample, expect Expectation, baseline []ForeignRecord) string {
	detail := ""
	for _, q := range Questions(expect, baseline) {
		if err, ok := s.Errors[q]; ok {
			detail += fmt.Sprintf("%s: %v\n", q, err)
			continue
		}
		ans, ok := s.Answers[q]
		if !ok {
			detail += fmt.Sprintf("%s: no answer in sample\n", q)
			continue
		}
		detail += fmt.Sprintf("%s: %s %v\n", q, dns.RcodeToString[ans.Rcode], recordValues(ans, q.Type))
	}
	return detail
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
// cleanup was an accepted update whose operations stayed within the
// allocation and its two markers — inserts, RRset deletions and
// whole-name deletions alike — and that each allowed record was both
// inserted and removed through the publisher's own updates.
func (f *liveFixture) inspectTrace(t *testing.T) {
	t.Helper()
	legacy, typed, err := txtexpect.MarkerNames(liveAlloc, livePrefix)
	if err != nil {
		t.Fatalf("derive markers: %v", err)
	}
	allowed := map[string]bool{
		opKey(dns.Fqdn(liveAlloc), dns.TypeA): true,
		opKey(legacy, dns.TypeTXT):            true,
		opKey(typed, dns.TypeTXT):             true,
	}

	entries := f.pub.Trace().Entries()
	if len(entries) == 0 {
		t.Fatal("no recorded exchanges from publication through cleanup")
	}
	if _, err := inspectUpdateOps(entries, allowed); err != nil {
		t.Fatalf("accepted UPDATE operations violated the contract: %v", err)
	}
}

// rejectLateSample proves a pass that reports its verdict after the
// deadline can never satisfy the checkpoint, even when every query
// answered inside it: the pass sleeps past the deadline before
// returning Match, and the polling loop must reject that late verdict.
// The companion stalled-marker test covers the deadline on a real
// checkpoint's own queries.
func (f *liveFixture) rejectLateSample(t *testing.T) {
	t.Helper()
	const rule = 600 * time.Millisecond
	diag, awaitErr := poll.Await(t.Context(), poll.Rule{Deadline: rule, Interval: time.Second}, func(pctx context.Context) poll.Result {
		// Reconcile and query inside the deadline...
		if err := f.pub.RunOnce(pctx); err != nil {
			return poll.Result{Verdict: poll.Retry, Detail: fmt.Sprintf("reconciliation: %v", err), Err: err}
		}
		if _, err := f.server.Query(pctx, liveAlloc, dns.TypeA); err != nil {
			return poll.Result{Verdict: poll.Retry, Detail: err.Error(), Err: err}
		}
		// ...then deliver the verdict after the deadline.
		time.Sleep(2 * rule)
		return poll.Result{Verdict: poll.Match, Detail: "late but complete sample"}
	})
	if awaitErr == nil {
		t.Fatal("a pass that reported Match after expiry satisfied the checkpoint")
	}
	// The rejection must come from the late verdict, not from an
	// unrelated expiry: the pass must have produced the matching result.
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
