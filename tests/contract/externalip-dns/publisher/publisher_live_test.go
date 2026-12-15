//go:build bindlive

package publisher

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
	"github.com/osac-project/osac/tests/contract/externalip-dns/txtexpect"
)

func newTestPublisher(t *testing.T, server *bind.Server) *Publisher {
	t.Helper()
	ctx := context.Background()
	pub, err := New(ctx, Options{
		Zone:       pinZone,
		ServerAddr: server.Addr(),
		Key:        server.Key(),
		OwnerID:    pinOwner,
		Prefix:     pinPrefix,
		Namespace:  feedNS,
	})
	if err != nil {
		t.Fatalf("New publisher: %v", err)
	}
	t.Cleanup(pub.Close)
	return pub
}

func markerCheck(t *testing.T, owner, resource string) func(dns.RR) error {
	t.Helper()
	return func(rr dns.RR) error {
		txt, ok := rr.(*dns.TXT)
		if !ok || len(txt.Txt) != 1 {
			return fmt.Errorf("not a single-string TXT: %v", rr)
		}
		h, err := txtexpect.ParseHeritage(txt.Txt[0])
		if err != nil {
			return err
		}
		if h.Owner != owner || h.Resource != resource {
			return fmt.Errorf("heritage owner=%q resource=%q, want %q/%q", h.Owner, h.Resource, owner, resource)
		}
		return nil
	}
}

func TestControllerPass(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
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
	pub := newTestPublisher(t, server)

	// One real annotated source against a fresh zone.
	setupCtx, setupCancel := context.WithTimeout(ctx, 10*time.Second)
	defer setupCancel()
	if err := pub.Feed().Stage(setupCtx, spec("svc-a", "uid-a", "alloc-a", "web."+pinZone, feedIPv4)); err != nil {
		t.Fatalf("stage: %v", err)
	}

	rctx, rcancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer rcancel()
	if err := pub.RunOnce(rctx); err != nil {
		t.Fatalf("first pass: %v", err)
	}

	// The update was signed, accepted and recorded.
	entries := pub.Trace().Entries()
	if len(entries) == 0 {
		t.Fatal("no recorded exchanges")
	}
	for _, e := range entries {
		if e.Err != nil || e.Response == nil || e.Response.Rcode != dns.RcodeSuccess {
			t.Fatalf("recorded exchange not accepted: %+v", e)
		}
	}

	// The first-pass source evidence names only the staged Service.
	if err := ValidateFirstRead(pub.Feed().LastRead(), ExpectEndpoints(
		spec("svc-a", "uid-a", "alloc-a", "web."+pinZone, feedIPv4),
	)); err != nil {
		t.Fatalf("first read: %v", err)
	}

	// Expected authoritative data: singleton A plus both ownership
	// markers with the correct owner and Service.
	for _, q := range []struct {
		name    string
		qtype   uint16
		checkRR func(dns.RR) error
	}{
		{"web." + pinZone, dns.TypeA, func(rr dns.RR) error {
			if a, ok := rr.(*dns.A); !ok || a.A.String() != feedIPv4 {
				return fmt.Errorf("A target %v", rr)
			}
			return nil
		}},
		{pinPrefix + "web." + pinZone, dns.TypeTXT, markerCheck(t, pinOwner, "service/"+feedNS+"/svc-a")},
		{pinPrefix + "a-web." + pinZone, dns.TypeTXT, markerCheck(t, pinOwner, "service/"+feedNS+"/svc-a")},
	} {
		ans, err := server.Query(ctx, q.name, q.qtype)
		if err != nil {
			t.Fatalf("query %s: %v", q.name, err)
		}
		if !ans.Authoritative || ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 1 {
			t.Fatalf("expected one authoritative answer for %s: %+v", q.name, ans)
		}
		if err := q.checkRR(ans.Answer[0]); err != nil {
			t.Fatalf("%s: %v", q.name, err)
		}
	}

	// A second pass with no changes is a genuine no-op: no new recorded
	// exchanges.
	entriesBefore := len(pub.Trace().Entries())
	nctx, ncancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer ncancel()
	if err := pub.RunOnce(nctx); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if got := len(pub.Trace().Entries()); got != entriesBefore {
		t.Fatalf("second pass wrote %d new exchanges", got-entriesBefore)
	}

	// A failed transfer can never yield a successful pass: stop the
	// server, so the AXFR dial fails, and require the pass to fail.
	if err := server.Stop(); err != nil {
		t.Fatalf("stop server: %v", err)
	}
	dctx, dcancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer dcancel()
	if err := pub.RunOnce(dctx); err == nil {
		t.Fatal("pass succeeded against a dead authority")
	}
	if got := pub.Trace().TransferErrors(); len(got) == 0 {
		t.Fatal("the failed transfer was not surfaced")
	}
}
