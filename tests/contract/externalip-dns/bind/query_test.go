package bind

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

const testZone = "k4m7s.access.example.test"

func mustRR(t *testing.T, s string) dns.RR {
	t.Helper()
	rr, err := dns.NewRR(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return rr
}

// absentMsg builds a response message with the given flags for Answer tests.
func absentMsg(aa bool, rcode int, answer, authority []dns.RR) *dns.Msg {
	m := new(dns.Msg)
	m.Authoritative = aa
	m.Rcode = rcode
	m.Answer = answer
	m.Ns = authority
	return m
}

func TestNegativeAnswer(t *testing.T) {
	name := "web." + testZone + "."
	soa := mustRR(t, testZone+". 60 IN SOA ns1."+testZone+". hostmaster."+testZone+". 1 3600 600 86400 60")
	aRR := mustRR(t, name+" 60 IN A 192.0.2.10")
	cnameRR := mustRR(t, name+" 60 IN CNAME other."+testZone+".")
	nsRR := mustRR(t, "sub."+testZone+". 60 IN NS ns1.sub."+testZone+".")

	tests := []struct {
		desc string
		a    *Answer
		want string // empty means proven absent
	}{
		{
			desc: "authoritative nxdomain",
			a:    newAnswer(absentMsg(true, dns.RcodeNameError, nil, []dns.RR{soa}), name, dns.TypeA),
		},
		{
			desc: "authoritative nodata",
			a:    newAnswer(absentMsg(true, dns.RcodeSuccess, nil, []dns.RR{soa}), name, dns.TypeA),
		},
		{
			desc: "missing aa",
			a:    newAnswer(absentMsg(false, dns.RcodeNameError, nil, nil), name, dns.TypeA),
			want: "not authoritative",
		},
		{
			desc: "truncated",
			a:    newAnswer(absentMsg(true, dns.RcodeNameError, nil, nil), name, dns.TypeA),
			want: "truncated",
		},
		{
			desc: "refused",
			a:    newAnswer(absentMsg(true, dns.RcodeRefused, nil, nil), name, dns.TypeA),
			want: dns.RcodeToString[dns.RcodeRefused],
		},
		{
			desc: "servfail",
			a:    newAnswer(absentMsg(true, dns.RcodeServerFailure, nil, nil), name, dns.TypeA),
			want: dns.RcodeToString[dns.RcodeServerFailure],
		},
		{
			desc: "record present",
			a:    newAnswer(absentMsg(true, dns.RcodeSuccess, []dns.RR{aRR}, nil), name, dns.TypeA),
			want: "record present",
		},
		{
			desc: "alias present",
			a:    newAnswer(absentMsg(true, dns.RcodeSuccess, []dns.RR{cnameRR}, nil), name, dns.TypeA),
			want: "alias present",
		},
		{
			desc: "referral present",
			a:    newAnswer(absentMsg(true, dns.RcodeSuccess, nil, []dns.RR{nsRR}), name, dns.TypeA),
			want: "referral present",
		},
	}
	for _, tc := range tests {
		if tc.desc == "truncated" {
			tc.a.Truncated = true
		}
		err := tc.a.Absent()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: expected proven absence, got %v", tc.desc, err)
		case tc.want != "" && err == nil:
			t.Errorf("%s: expected rejection %q, got proven absence", tc.desc, tc.want)
		case tc.want != "" && err != nil:
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: error %q does not mention %q", tc.desc, err.Error(), tc.want)
			}
		}
	}
}

// TestQueryTransportFailure proves a transport failure can never be
// mistaken for a proven absence.
func TestQueryTransportFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// A loopback port with no listener: the exchange must fail.
	s := &Server{addr: "127.0.0.1:1", zone: testZone}
	if _, err := s.Query(ctx, "web."+testZone, dns.TypeA); err == nil {
		t.Fatal("expected transport error for unreachable server")
	}
}
