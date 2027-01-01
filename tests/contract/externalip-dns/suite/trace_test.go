package suite

import (
	"errors"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/publisher"
)

func acceptedEntry(t *testing.T, mutate func(*dns.Msg)) publisher.TraceEntry {
	t.Helper()
	m := new(dns.Msg)
	m.SetUpdate("zone.example.test.")
	if mutate != nil {
		mutate(m)
	}
	return publisher.TraceEntry{Request: m, Response: &dns.Msg{MsgHdr: dns.MsgHdr{Rcode: dns.RcodeSuccess}}}
}

func mustTraceRR(t *testing.T, s string) dns.RR {
	t.Helper()
	rr, err := dns.NewRR(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return rr
}

func webAllowed(keys ...string) map[string]bool {
	allowed := map[string]bool{}
	for _, k := range keys {
		allowed[k] = true
	}
	return allowed
}

const (
	webAKey   = "web.zone.example.test.|A"
	webTXTKey = "web.zone.example.test.|TXT"
)

func TestInspectUpdateOps(t *testing.T) {
	webA := "web.zone.example.test. 60 IN A 192.0.2.10"
	webTXT := "web.zone.example.test. 60 IN TXT \"v\""

	webOnly := webAllowed(webAKey)
	webBoth := webAllowed(webAKey, webTXTKey)
	tests := []struct {
		name    string
		entries []publisher.TraceEntry
		allowed map[string]bool
		wantOps []traceOp
		wantErr string
	}{
		{
			name: "rrset deletion via class NONE",
			entries: []publisher.TraceEntry{
				acceptedEntry(t, func(m *dns.Msg) { m.Insert([]dns.RR{mustTraceRR(t, webA)}) }),
				acceptedEntry(t, func(m *dns.Msg) { m.Remove([]dns.RR{mustTraceRR(t, webA)}) }),
			},
			allowed: webOnly,
			wantOps: []traceOp{{opInsert, webAKey}, {opRemoveRRset, webAKey}},
		},
		{
			name: "rrset deletion via class ANY",
			entries: []publisher.TraceEntry{
				acceptedEntry(t, func(m *dns.Msg) { m.Insert([]dns.RR{mustTraceRR(t, webA)}) }),
				acceptedEntry(t, func(m *dns.Msg) { m.RemoveRRset([]dns.RR{mustTraceRR(t, webA)}) }),
			},
			allowed: webOnly,
			wantOps: []traceOp{{opInsert, webAKey}, {opRemoveRRset, webAKey}},
		},
		{
			name: "whole-name deletion credits every allowed type",
			entries: []publisher.TraceEntry{
				acceptedEntry(t, func(m *dns.Msg) { m.Insert([]dns.RR{mustTraceRR(t, webA), mustTraceRR(t, webTXT)}) }),
				acceptedEntry(t, func(m *dns.Msg) { m.RemoveName([]dns.RR{mustTraceRR(t, webA)}) }),
			},
			allowed: webBoth,
			wantOps: []traceOp{
				{opInsert, webAKey},
				{opInsert, webTXTKey},
				{opRemoveName, "web.zone.example.test.|ANY"},
			},
		},
		{
			name: "delete and add within one message keep order",
			entries: []publisher.TraceEntry{
				acceptedEntry(t, func(m *dns.Msg) { m.Insert([]dns.RR{mustTraceRR(t, webA)}) }),
				acceptedEntry(t, func(m *dns.Msg) {
					m.Remove([]dns.RR{mustTraceRR(t, webA)})
					m.Insert([]dns.RR{mustTraceRR(t, webA)})
				}),
			},
			allowed: webOnly,
			wantOps: []traceOp{
				{opInsert, webAKey},
				{opRemoveRRset, webAKey},
				{opInsert, webAKey},
			},
		},
		{
			name: "inserting a foreign control record fails",
			entries: []publisher.TraceEntry{
				acceptedEntry(t, func(m *dns.Msg) {
					m.Insert([]dns.RR{mustTraceRR(t, "other.zone.example.test. 60 IN A 192.0.2.200")})
				}),
			},
			allowed: webBoth,
			wantErr: "unexpected record other.zone.example.test.|A",
		},
		{
			name: "whole-name deletion of a foreign name fails",
			entries: []publisher.TraceEntry{
				acceptedEntry(t, func(m *dns.Msg) {
					m.RemoveName([]dns.RR{mustTraceRR(t, "other.zone.example.test. 60 IN A 192.0.2.200")})
				}),
			},
			allowed: webBoth,
			wantErr: "unexpected name other.zone.example.test.",
		},
		{
			name: "a rejected exchange fails inspection",
			entries: []publisher.TraceEntry{
				{Request: new(dns.Msg), Err: errors.New("no reply")},
			},
			wantErr: "not an accepted update",
		},
		{
			name:    "an empty trace never touched the allowed records",
			entries: nil,
			allowed: webOnly,
			wantErr: "never inserted web.zone.example.test.|A",
		},
	}

	for _, tc := range tests {
		ops, err := inspectUpdateOps(tc.entries, tc.allowed)
		switch {
		case tc.wantErr != "":
			if err == nil {
				t.Errorf("%s: expected failure %q, got ops %v", tc.name, tc.wantErr, ops)
			} else if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: error %q does not mention %q", tc.name, err.Error(), tc.wantErr)
			}
		case err != nil:
			t.Errorf("%s: unexpected failure: %v", tc.name, err)
		default:
			if len(ops) != len(tc.wantOps) {
				t.Fatalf("%s: want %d ordered ops, got %v", tc.name, len(tc.wantOps), ops)
			}
			for i, want := range tc.wantOps {
				if ops[i] != want {
					t.Errorf("%s: op %d = %+v, want %+v", tc.name, i, ops[i], want)
				}
			}
		}
	}
}

func TestClassifyUpdateOpsRejectsUnknownClass(t *testing.T) {
	rr := mustTraceRR(t, "web.zone.example.test. 60 IN A 192.0.2.10")
	entry := acceptedEntry(t, func(m *dns.Msg) { m.Insert([]dns.RR{rr}) })
	// Corrupt the class to something RFC 2136 does not define for updates.
	entry.Request.Ns[0].Header().Class = dns.ClassCHAOS
	_, err := classifyUpdateOps([]publisher.TraceEntry{entry})
	if err == nil {
		t.Fatal("an unclassifiable operation must fail classification")
	}
	if !strings.Contains(err.Error(), "unclassifiable") {
		t.Errorf("error %q does not mention the classification failure", err)
	}
}
