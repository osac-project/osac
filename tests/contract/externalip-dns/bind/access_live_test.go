//go:build bindlive

package bind

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/bodgit/tsig"
	"github.com/miekg/dns"
)

func TestZoneAccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	s1, err := Start(ctx, testZone)
	if err != nil {
		t.Fatalf("start first server: %v", err)
	}
	t.Cleanup(func() {
		if err := s1.Stop(); err != nil {
			t.Errorf("first server cleanup: %v", err)
		}
	})
	s2, err := Start(ctx, testZone)
	if err != nil {
		t.Fatalf("start second server: %v", err)
	}
	t.Cleanup(func() {
		if err := s2.Stop(); err != nil {
			t.Errorf("second server cleanup: %v", err)
		}
	})

	// A signed update on the first server must succeed and be visible.
	foreign := "foreign." + testZone + "."
	insert := new(dns.Msg)
	insert.SetUpdate(dns.Fqdn(testZone))
	insert.Insert([]dns.RR{mustRR(t, foreign+" 60 IN A 192.0.2.99")})
	if err := s1.SignedUpdate(ctx, insert); err != nil {
		t.Fatalf("signed update: %v", err)
	}
	ans, err := s1.Query(ctx, foreign, dns.TypeA)
	if err != nil {
		t.Fatalf("query after update: %v", err)
	}
	if !ans.Authoritative || ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 1 {
		t.Fatalf("updated record not visible: %+v", ans)
	}

	// A signed transfer must include the updated record.
	rrs, err := s1.SignedTransfer(ctx)
	if err != nil {
		t.Fatalf("signed transfer: %v", err)
	}
	found := false
	for _, rr := range rrs {
		if rr.Header().Name == dns.Fqdn(foreign) && rr.Header().Rrtype == dns.TypeA {
			found = true
		}
	}
	if !found {
		t.Fatalf("signed transfer missing %s: %v", foreign, rrs)
	}

	// Unsigned update must reach the server and be rejected.
	if resp, err := rawExchange(ctx, s1, insert); err != nil {
		t.Fatalf("unsigned update did not reach the server: %v", err)
	} else if resp.Rcode == dns.RcodeSuccess {
		t.Fatalf("unsigned update accepted: %s", dns.RcodeToString[resp.Rcode])
	}

	// Wrong-key update must be rejected. The server's TSIG error surfaces
	// either as a response code or as a client-side verification error.
	// Wrong-key update must be rejected. The key is generated at runtime
	// so no secret-shaped value is ever a source literal.
	wrongSecret := make([]byte, 32)
	if _, err := rand.Read(wrongSecret); err != nil {
		t.Fatalf("crypto/rand unavailable: %v", err)
	}
	wrongKey := TSIGKey{
		Name:      "wrong-key",
		Algorithm: "hmac-sha256",
		SecretB64: base64.StdEncoding.EncodeToString(wrongSecret),
	}
	resp, err := keyedExchange(ctx, s1, insert, wrongKey)
	recognizedTSIG := errors.Is(err, dns.ErrSig) || errors.Is(err, dns.ErrAuth) ||
		errors.Is(err, dns.ErrTime) || errors.Is(err, dns.ErrNoSig)
	explicitRefusal := resp != nil && (resp.Rcode == dns.RcodeRefused || resp.Rcode == dns.RcodeNotAuth)
	switch {
	case resp == nil:
		// Transport failure or empty reply, never rejection evidence.
		t.Fatalf("wrong-key update did not reach the server: %v", err)
	case err == nil && resp.Rcode == dns.RcodeSuccess:
		t.Fatalf("wrong-key update accepted: %s", dns.RcodeToString[resp.Rcode])
	case err != nil && !recognizedTSIG:
		// Mismatched IDs, unpacking failures and other client errors
		// are not TSIG rejection evidence.
		t.Fatalf("wrong-key update failed with an unrecognized client error: %v", err)
	case !explicitRefusal:
		t.Fatalf("wrong-key update produced %s without an explicit refusal", dns.RcodeToString[resp.Rcode])
	}
	// The recognized rejection evidence: an explicit REFUSED or NOTAUTH
	// response, carrying at most a TSIG verification failure.

	// Unsigned transfer must be refused by the server itself: one
	// request establishes both the explicit refusal and the absence of
	// any transferred records — a transport failure, a silent server,
	// an accepted transfer or records inside the refusal all fail.
	probe, err := rawTransferProbe(ctx, s1)
	if err != nil {
		t.Fatalf("unsigned transfer probe did not reach the server: %v", err)
	}
	if probe.Rcode != dns.RcodeRefused && probe.Rcode != dns.RcodeNotAuth {
		t.Fatalf("unsigned transfer not refused: %s", dns.RcodeToString[probe.Rcode])
	}
	if len(probe.Answer) > 0 {
		t.Fatalf("unsigned transfer refusal carried records: %v", probe.Answer)
	}

	// The write to the first server must not affect the second.
	ans2, err := s2.Query(ctx, foreign, dns.TypeA)
	if err != nil {
		t.Fatalf("query second server: %v", err)
	}
	if err := ans2.Absent(); err != nil {
		t.Fatalf("second server affected by first server's write: %v", err)
	}
}

func rawExchange(ctx context.Context, s *Server, m *dns.Msg) (*dns.Msg, error) {
	m = m.Copy()
	m.Id = dns.Id()
	c := &dns.Client{Net: "tcp", Timeout: timeoutFrom(ctx)}
	resp, _, err := c.ExchangeContext(ctx, m, s.Addr())
	return resp, err
}

func keyedExchange(ctx context.Context, s *Server, m *dns.Msg, key TSIGKey) (*dns.Msg, error) {
	m = m.Copy()
	m.Id = dns.Id()
	m.SetTsig(dns.Fqdn(key.Name), dns.HmacSHA256, 300, time.Now().Unix())
	c := &dns.Client{Net: "tcp", Timeout: timeoutFrom(ctx)}
	c.TsigProvider = tsig.HMAC{dns.Fqdn(key.Name): key.SecretB64}
	resp, _, err := c.ExchangeContext(ctx, m, s.Addr())
	return resp, err
}
