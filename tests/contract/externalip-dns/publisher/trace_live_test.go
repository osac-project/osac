//go:build bindlive

package publisher

import (
	"context"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
)

func TestSignedExchange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	server, err := bind.Start(ctx, pinZone)
	if err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Errorf("fixture server cleanup: %v", err)
		}
	})

	tr := NewTrace(server.Addr(), server.Key())
	tr.BeginPass(context.Background(), time.Now().Add(30*time.Second))

	// A signed update must be accepted and recorded with its response.
	update := updateMsg(t, pinZone)
	if err := tr.SendMessage(update); err != nil {
		t.Fatalf("signed update: %v", err)
	}
	entries := tr.Entries()
	if len(entries) != 1 {
		t.Fatalf("want one recorded entry, got %d", len(entries))
	}
	if entries[0].Err != nil || entries[0].Response == nil || entries[0].Response.Rcode != dns.RcodeSuccess {
		t.Fatalf("recorded exchange not a success: %+v", entries[0])
	}
	if entries[0].Request == nil || len(entries[0].Request.Ns) == 0 {
		t.Fatalf("the update request must be captured verbatim: %+v", entries[0])
	}
	// The caller's message must not have been mutated by signing.
	if len(update.Extra) != 0 {
		t.Fatal("SendMessage must not mutate the caller's message")
	}

	// The record must be visible to the authority.
	ans, err := server.Query(ctx, "record."+pinZone, dns.TypeA)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if !ans.Authoritative || len(ans.Answer) == 0 {
		t.Fatalf("updated record not visible: %+v", ans)
	}

	// A signed transfer must return the record and complete cleanly.
	m := new(dns.Msg)
	m.SetAxfr(dns.Fqdn(pinZone))
	env, err := tr.IncomeTransfer(m, server.Addr())
	if err != nil {
		t.Fatalf("signed transfer: %v", err)
	}
	found := false
	for e := range env {
		if e.Error != nil {
			t.Fatalf("transfer envelope error: %v", e.Error)
		}
		for _, rr := range e.RR {
			if rr.Header().Name == dns.Fqdn("record."+pinZone) && rr.Header().Rrtype == dns.TypeA {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("signed transfer missing the updated record")
	}
	if got := tr.TransferErrors(); len(got) != 0 {
		t.Fatalf("clean transfer recorded errors: %v", got)
	}
}
