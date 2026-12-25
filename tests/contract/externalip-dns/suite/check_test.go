package suite

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
)

const (
	zoneName   = "k4m7s.access.example.test"
	allocName  = "web." + zoneName
	legacyName = "external-dns-web." + zoneName
	typedName  = "external-dns-a-web." + zoneName
	foreignA   = "other." + zoneName
	foreignTXT = "external-dns-other." + zoneName
	testIPv4   = "192.0.2.10"
	owner      = "fixture-publisher"
	service    = "service/ns1/svc-web"
)

func rr(t *testing.T, s string) dns.RR {
	t.Helper()
	parsed, err := dns.NewRR(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return parsed
}

func presentSample(t *testing.T) Sample {
	t.Helper()
	return Sample{
		Answers: map[Question]*bind.Answer{
			{Name: allocName + ".", Type: dns.TypeA}: {
				Name:          allocName + ".",
				Type:          dns.TypeA,
				Authoritative: true,
				Rcode:         dns.RcodeSuccess,
				Answer:        []dns.RR{rr(t, allocName+". 60 IN A "+testIPv4)},
			},
			{Name: legacyName + ".", Type: dns.TypeTXT}: {
				Name:          legacyName + ".",
				Type:          dns.TypeTXT,
				Authoritative: true,
				Rcode:         dns.RcodeSuccess,
				Answer:        []dns.RR{rr(t, legacyName+`. 60 IN TXT "heritage=external-dns,external-dns/owner=`+owner+`,external-dns/resource=`+service+`"`)},
			},
			{Name: typedName + ".", Type: dns.TypeTXT}: {
				Name:          typedName + ".",
				Type:          dns.TypeTXT,
				Authoritative: true,
				Rcode:         dns.RcodeSuccess,
				Answer:        []dns.RR{rr(t, typedName+`. 60 IN TXT "heritage=external-dns,external-dns/owner=`+owner+`,external-dns/resource=`+service+`"`)},
			},
			{Name: foreignA + ".", Type: dns.TypeA}: {
				Name:          foreignA + ".",
				Type:          dns.TypeA,
				Authoritative: true,
				Rcode:         dns.RcodeSuccess,
				Answer:        []dns.RR{rr(t, foreignA+". 60 IN A 192.0.2.200")},
			},
			{Name: foreignTXT + ".", Type: dns.TypeTXT}: {
				Name:          foreignTXT + ".",
				Type:          dns.TypeTXT,
				Authoritative: true,
				Rcode:         dns.RcodeSuccess,
				Answer:        []dns.RR{rr(t, foreignTXT+`. 60 IN TXT "heritage=external-dns,external-dns/owner=someone-else,external-dns/resource=service/other/other-svc"`)},
			},
		},
	}
}

func expectPresent() Expectation {
	return Expectation{
		Allocation: allocName + ".",
		IPv4:       testIPv4,
		Owner:      owner,
		Service:    service,
		Prefix:     "external-dns-",
		Markers:    []string{legacyName + ".", typedName + "."},
	}
}

func baseline() []ForeignRecord {
	return []ForeignRecord{
		{Name: foreignA + ".", Type: dns.TypeA, Values: []string{"192.0.2.200"}},
		{Name: foreignTXT + ".", Type: dns.TypeTXT, Values: []string{"heritage=external-dns,external-dns/owner=someone-else,external-dns/resource=service/other/other-svc"}},
	}
}

func expectOneFailure(t *testing.T, sample Sample, expect Expectation, base []ForeignRecord, wantSub string) {
	t.Helper()
	failures := Check(sample, expect, base)
	if len(failures) == 0 {
		t.Fatalf("expected a failure mentioning %q, got none", wantSub)
	}
	for _, f := range failures {
		if strings.Contains(f, wantSub) {
			return
		}
	}
	t.Fatalf("failures %v do not mention %q", failures, wantSub)
}

func TestCheckSample(t *testing.T) {
	s := presentSample(t)
	if failures := Check(s, expectPresent(), baseline()); len(failures) != 0 {
		t.Fatalf("valid sample rejected: %v", failures)
	}

	// Dropping each expected question fails with that question named.
	for _, q := range []Question{
		{Name: allocName + ".", Type: dns.TypeA},
		{Name: legacyName + ".", Type: dns.TypeTXT},
		{Name: typedName + ".", Type: dns.TypeTXT},
		{Name: foreignA + ".", Type: dns.TypeA},
		{Name: foreignTXT + ".", Type: dns.TypeTXT},
	} {
		dropped := presentSample(t)
		delete(dropped.Answers, q)
		expectOneFailure(t, dropped, expectPresent(), baseline(), q.Name)
	}

	// A transport error on any question is a failure, never absence.
	errored := presentSample(t)
	errored.Errors = map[Question]error{
		{Name: allocName + ".", Type: dns.TypeA}: fmt.Errorf("i/o timeout"),
	}
	expectOneFailure(t, errored, expectPresent(), baseline(), "i/o timeout")

	// Wrong owner on one marker.
	wrongOwner := presentSample(t)
	wrongOwner.Answers[Question{Name: legacyName + ".", Type: dns.TypeTXT}].Answer = []dns.RR{
		rr(t, legacyName+`. 60 IN TXT "heritage=external-dns,external-dns/owner=intruder,external-dns/resource=`+service+`"`),
	}
	expectOneFailure(t, wrongOwner, expectPresent(), baseline(), "owner")

	// Extra address on the allocation.
	extraAddr := presentSample(t)
	extraAddr.Answers[Question{Name: allocName + ".", Type: dns.TypeA}].Answer = []dns.RR{
		rr(t, allocName+". 60 IN A "+testIPv4),
		rr(t, allocName+". 60 IN A 192.0.2.99"),
	}
	expectOneFailure(t, extraAddr, expectPresent(), baseline(), "singleton")

	// Mixed old and new resource labels across the two markers.
	mixed := presentSample(t)
	mixed.Answers[Question{Name: typedName + ".", Type: dns.TypeTXT}].Answer = []dns.RR{
		rr(t, typedName+`. 60 IN TXT "heritage=external-dns,external-dns/owner=`+owner+`,external-dns/resource=service/ns1/svc-old"`),
	}
	expectOneFailure(t, mixed, expectPresent(), baseline(), "service/ns1/svc-old")

	// Foreign value changed.
	foreignChanged := presentSample(t)
	foreignChanged.Answers[Question{Name: foreignA + ".", Type: dns.TypeA}].Answer = []dns.RR{
		rr(t, foreignA+". 60 IN A 192.0.2.201"),
	}
	expectOneFailure(t, foreignChanged, expectPresent(), baseline(), foreignA)

	// A non-authoritative positive answer on a required question is a
	// failure even when the record content is correct.
	nonAuth := presentSample(t)
	nonAuth.Answers[Question{Name: typedName + ".", Type: dns.TypeTXT}].Authoritative = false
	expectOneFailure(t, nonAuth, expectPresent(), baseline(), "not authoritative")
}

func TestCheckAbsence(t *testing.T) {
	// Three independently valid negatives: allocation A and both markers
	// must each prove absence authoritatively.
	absent := Sample{Answers: map[Question]*bind.Answer{}}
	for _, name := range []string{allocName, legacyName, typedName} {
		absent.Answers[Question{Name: name + ".", Type: dns.TypeA}] = &bind.Answer{
			Name:          name + ".",
			Type:          dns.TypeA,
			Authoritative: true,
			Rcode:         dns.RcodeNameError,
		}
		absent.Answers[Question{Name: name + ".", Type: dns.TypeTXT}] = &bind.Answer{
			Name:          name + ".",
			Type:          dns.TypeTXT,
			Authoritative: true,
			Rcode:         dns.RcodeNameError,
		}
	}
	absent.Answers[Question{Name: foreignA + ".", Type: dns.TypeA}] = presentSample(t).Answers[Question{Name: foreignA + ".", Type: dns.TypeA}]
	absent.Answers[Question{Name: foreignTXT + ".", Type: dns.TypeTXT}] = presentSample(t).Answers[Question{Name: foreignTXT + ".", Type: dns.TypeTXT}]

	expect := expectPresent()
	expect.Absent = true
	if failures := Check(absent, expect, baseline()); len(failures) != 0 {
		t.Fatalf("valid absence rejected: %v", failures)
	}

	// One of the three negatives missing its authority fails that question.
	badNeg := absent
	badNeg.Answers = cloneAnswers(absent.Answers)
	badNeg.Answers[Question{Name: typedName + ".", Type: dns.TypeTXT}].Rcode = dns.RcodeServerFailure
	expectOneFailure(t, badNeg, expect, baseline(), typedName)

	// A non-authoritative negative can never prove absence, even with an
	// NXDOMAIN rcode — the false-pass risk the withdrawal checkpoint
	// exists to prevent.
	nonAuthNeg := absent
	nonAuthNeg.Answers = cloneAnswers(absent.Answers)
	nonAuthNeg.Answers[Question{Name: allocName + ".", Type: dns.TypeA}].Authoritative = false
	expectOneFailure(t, nonAuthNeg, expect, baseline(), "not authoritative")
}

func TestCheckBaselineOrder(t *testing.T) {
	// Multi-valued foreign controls compare as sets, ignoring RR order.
	multi := presentSample(t)
	multiName := "two-values." + zoneName + "."
	multi.Answers[Question{Name: multiName, Type: dns.TypeTXT}] = &bind.Answer{
		Name:          multiName,
		Type:          dns.TypeTXT,
		Authoritative: true,
		Rcode:         dns.RcodeSuccess,
		Answer: []dns.RR{
			rr(t, multiName+` 60 IN TXT "second-value"`),
			rr(t, multiName+` 60 IN TXT "first-value"`),
		},
	}
	base := append(baseline(), ForeignRecord{
		Name:   multiName,
		Type:   dns.TypeTXT,
		Values: []string{"first-value", "second-value"},
	})
	if failures := Check(multi, expectPresent(), base); len(failures) != 0 {
		t.Fatalf("reordered multi-valued control rejected: %v", failures)
	}
}

func TestCheckMarkerDecoding(t *testing.T) {
	// A marker whose name does not decode to the allocation is rejected
	// even with perfect heritage.
	s := presentSample(t)
	strayMarker := "external-dns-web-2." + zoneName + "."
	s.Answers[Question{Name: strayMarker, Type: dns.TypeTXT}] = &bind.Answer{
		Name:          strayMarker,
		Type:          dns.TypeTXT,
		Authoritative: true,
		Rcode:         dns.RcodeSuccess,
		Answer:        []dns.RR{rr(t, strayMarker+` 60 IN TXT "heritage=external-dns,external-dns/owner=`+owner+`,external-dns/resource=`+service+`"`)},
	}
	expect := expectPresent()
	expect.Markers = []string{legacyName + ".", strayMarker}
	expectOneFailure(t, s, expect, baseline(), "decode")
}

// failingQuerier simulates an unreachable authority: every question
// fails at the transport layer.
type failingQuerier struct{}

func (failingQuerier) Query(ctx context.Context, name string, qtype uint16) (*bind.Answer, error) {
	return nil, fmt.Errorf("i/o timeout")
}

// TestSampleRecordsTransportErrors proves transport failures land in the
// sample's Errors, never in Answers, and that Check treats them as
// failures rather than evidence of absence.
func TestSampleRecordsTransportErrors(t *testing.T) {
	collector := &Collector{Server: failingQuerier{}}
	expect := Expectation{
		Allocation: allocName + ".",
		Absent:     true,
		Markers:    []string{legacyName + "."},
	}
	sample := collector.Sample(context.Background(), expect, baseline())

	questions := Questions(expect, baseline())
	if len(sample.Errors) != len(questions) {
		t.Fatalf("want every question errored (%d), got %d errors", len(questions), len(sample.Errors))
	}
	if len(sample.Answers) != 0 {
		t.Fatalf("transport failures produced answers: %v", sample.Answers)
	}
	failures := Check(sample, expect, baseline())
	if len(failures) == 0 {
		t.Fatal("transport errors must never satisfy a checkpoint")
	}
	for _, failure := range failures {
		if !strings.Contains(failure, "i/o timeout") {
			t.Fatalf("failure %q does not carry the transport error", failure)
		}
	}
}

func cloneAnswers(in map[Question]*bind.Answer) map[Question]*bind.Answer {
	out := make(map[Question]*bind.Answer, len(in))
	for k, v := range in {
		c := *v
		out[k] = &c
	}
	return out
}
