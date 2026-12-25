// Package suite collects and evaluates complete checkpoint samples for
// the ExternalIP DNS contract lifecycle.
package suite

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
	"github.com/osac-project/osac/tests/contract/externalip-dns/txtexpect"
)

// Question is one DNS question asked of the authority.
type Question struct {
	Name string
	Type uint16
}

func (q Question) String() string {
	return fmt.Sprintf("%s %s", q.Name, dns.TypeToString[q.Type])
}

// Sample is one pass's fresh observations for every question of a
// checkpoint. An entry in Errors means the question could not be asked;
// an answer missing from both maps means the pass was incomplete.
type Sample struct {
	Answers map[Question]*bind.Answer
	Errors  map[Question]error
}

// Expectation describes what one checkpoint requires of the authority.
type Expectation struct {
	Allocation string
	IPv4       string
	Owner      string
	Service    string
	Prefix     string
	// Markers lists the expected ownership marker FQDNs; index 0 is the
	// legacy marker and index 1 the typed marker, matching
	// txtexpect.MarkerNames' return order.
	Markers []string
	Absent  bool
}

// ForeignRecord is one baseline control record that must survive every
// checkpoint unchanged.
type ForeignRecord struct {
	Name   string
	Type   uint16
	Values []string
}

// Check evaluates one complete sample against the expectation and the
// foreign baseline, ignoring record order. It returns the specific
// failure reasons; an empty result means the checkpoint passed.
func Check(s Sample, expect Expectation, baseline []ForeignRecord) []string {
	s = normalizeSample(s)
	expect = normalizeExpectation(expect)
	base := make([]ForeignRecord, len(baseline))
	for i, fr := range baseline {
		fr.Name = canonical(fr.Name)
		base[i] = fr
	}
	var failures []string
	if expect.Absent {
		failures = append(failures, checkAbsence(s, expect)...)
	} else {
		failures = append(failures, checkPresence(s, expect)...)
	}
	return append(failures, checkBaseline(s, base)...)
}

// canonical normalizes a DNS name for question keys: FQDN form, lower
// case, matching the comparison semantics of DNS.
func canonical(name string) string {
	return strings.ToLower(dns.Fqdn(name))
}

func normalizeSample(s Sample) Sample {
	out := Sample{Answers: make(map[Question]*bind.Answer, len(s.Answers)), Errors: make(map[Question]error, len(s.Errors))}
	for q, a := range s.Answers {
		out.Answers[Question{Name: canonical(q.Name), Type: q.Type}] = a
	}
	for q, err := range s.Errors {
		out.Errors[Question{Name: canonical(q.Name), Type: q.Type}] = err
	}
	return out
}

func normalizeExpectation(e Expectation) Expectation {
	e.Allocation = canonical(e.Allocation)
	for i, m := range e.Markers {
		e.Markers[i] = canonical(m)
	}
	return e
}

func lookup(s Sample, q Question) (*bind.Answer, error) {
	if err, ok := s.Errors[q]; ok {
		return nil, err
	}
	ans, ok := s.Answers[q]
	if !ok || ans == nil {
		return nil, fmt.Errorf("no answer in sample")
	}
	return ans, nil
}

func requireAuthoritative(q Question, ans *bind.Answer) []string {
	label := q.String()
	if ans.Truncated {
		return []string{label + ": truncated response"}
	}
	if !ans.Authoritative {
		return []string{label + ": not authoritative"}
	}
	if ans.Rcode != dns.RcodeSuccess {
		return []string{fmt.Sprintf("%s: %s", label, dns.RcodeToString[ans.Rcode])}
	}
	return nil
}

func checkPresence(s Sample, expect Expectation) []string {
	var failures []string

	// Evaluate every question even when an earlier one fails, so the
	// failure list carries the whole sample's evidence.
	aq := Question{Name: expect.Allocation, Type: dns.TypeA}
	ans, err := lookup(s, aq)
	if err != nil {
		failures = append(failures, fmt.Sprintf("%s: %v", aq, err))
	} else if f := requireAuthoritative(aq, ans); len(f) > 0 {
		failures = append(failures, f...)
	} else {
		ips := recordValues(ans, dns.TypeA)
		if len(ips) != 1 {
			failures = append(failures, fmt.Sprintf("%s: want singleton IPv4, got %d values %v", aq, len(ips), ips))
		} else if ips[0] != expect.IPv4 {
			failures = append(failures, fmt.Sprintf("%s: want %s, got %s", aq, expect.IPv4, ips[0]))
		}
	}

	for _, marker := range expect.Markers {
		failures = append(failures, checkMarker(s, expect, marker)...)
	}
	return failures
}

func checkMarker(s Sample, expect Expectation, marker string) []string {
	q := Question{Name: marker, Type: dns.TypeTXT}
	ans, err := lookup(s, q)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", q, err)}
	}
	if f := requireAuthoritative(q, ans); len(f) > 0 {
		return f
	}
	values := recordValues(ans, dns.TypeTXT)
	if len(values) != 1 {
		return []string{fmt.Sprintf("%s: want exactly one ownership value, got %d: %v", q, len(values), values)}
	}
	h, err := txtexpect.ParseHeritage(values[0])
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", q, err)}
	}
	if h.Owner != expect.Owner {
		return []string{fmt.Sprintf("%s: owner %q, want %q", q, h.Owner, expect.Owner)}
	}
	if h.Resource != expect.Service {
		return []string{fmt.Sprintf("%s: resource %q, want %q", q, h.Resource, expect.Service)}
	}
	if !txtexpect.MarkerDecodesTo(marker, expect.Prefix, expect.Allocation) {
		return []string{fmt.Sprintf("%s: does not decode to allocation %s", q, expect.Allocation)}
	}
	return nil
}

// checkAbsence requires three independently valid negatives: the
// allocation A record and every expected ownership marker must each be
// proven absent by an authoritative negative answer.
func checkAbsence(s Sample, expect Expectation) []string {
	var failures []string
	questions := []Question{{Name: expect.Allocation, Type: dns.TypeA}}
	for _, marker := range expect.Markers {
		questions = append(questions, Question{Name: marker, Type: dns.TypeTXT})
	}
	for _, q := range questions {
		ans, err := lookup(s, q)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", q, err))
			continue
		}
		if aerr := ans.Absent(); aerr != nil {
			failures = append(failures, fmt.Sprintf("%v", aerr))
		}
	}
	return failures
}

func checkBaseline(s Sample, baseline []ForeignRecord) []string {
	var failures []string
	for _, fr := range baseline {
		q := Question{Name: fr.Name, Type: fr.Type}
		ans, err := lookup(s, q)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", q, err))
			continue
		}
		if f := requireAuthoritative(q, ans); len(f) > 0 {
			failures = append(failures, f...)
			continue
		}
		got := recordValues(ans, fr.Type)
		want := append([]string(nil), fr.Values...)
		sort.Strings(got)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			failures = append(failures, fmt.Sprintf("%s: foreign control changed: got %v, want %v", q, got, want))
		}
	}
	return failures
}

func recordValues(ans *bind.Answer, qtype uint16) []string {
	var values []string
	for _, rr := range ans.Answer {
		h := rr.Header()
		if !strings.EqualFold(h.Name, ans.Name) || h.Rrtype != qtype {
			continue
		}
		switch typed := rr.(type) {
		case *dns.A:
			values = append(values, typed.A.String())
		case *dns.TXT:
			values = append(values, strings.Join(typed.Txt, ""))
		}
	}
	return values
}
