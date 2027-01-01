package bind

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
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
			desc: "nxdomain with alias",
			a:    newAnswer(absentMsg(true, dns.RcodeNameError, []dns.RR{cnameRR}, nil), name, dns.TypeA),
			want: "alias present",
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

// TestStartRejectsMissingBinary pins the binary-resolution contract: an
// explicitly configured BIND9_BIN must be an executable file, and a named
// missing from PATH must fail, before any process is spawned.
func TestStartRejectsMissingBinary(t *testing.T) {
	t.Setenv("BIND9_BIN", "/nonexistent/named")
	if _, err := Start(context.Background(), testZone); err == nil {
		t.Fatal("a missing BIND9_BIN must fail fast")
	}

	t.Setenv("BIND9_BIN", t.TempDir())
	if _, err := Start(context.Background(), testZone); err == nil {
		t.Fatal("a directory as BIND9_BIN must fail fast")
	}

	t.Setenv("BIND9_BIN", "")
	t.Setenv("PATH", "/nonexistent")
	if _, err := Start(context.Background(), testZone); err == nil {
		t.Fatal("a named missing from PATH must fail fast")
	}
}

// TestQueryRetriesTruncatedUDPOverTCP proves the query contract: a
// truncated UDP answer is retried over TCP within the same deadline.
func TestQueryRetriesTruncatedUDPOverTCP(t *testing.T) {
	answer, err := dns.NewRR("web." + testZone + ". 60 IN A 192.0.2.10")
	if err != nil {
		t.Fatalf("parse RR: %v", err)
	}
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Authoritative = true
		m.Answer = []dns.RR{answer}
		if _, udp := w.RemoteAddr().(*net.UDPAddr); udp {
			m.Truncated = true
			m.Answer = nil
		}
		_ = w.WriteMsg(m)
	})

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	udpServer := &dns.Server{PacketConn: pc, Handler: handler}
	tcpServer := &dns.Server{Listener: l, Handler: handler}
	go func() { _ = udpServer.ActivateAndServe() }()
	go func() { _ = tcpServer.ActivateAndServe() }()
	t.Cleanup(func() {
		_ = udpServer.Shutdown()
		_ = tcpServer.Shutdown()
	})

	s := &Server{addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), zone: testZone}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ans, err := s.Query(ctx, "web."+testZone, dns.TypeA)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if ans.Truncated || !ans.Authoritative || len(ans.Answer) != 1 {
		t.Fatalf("truncated UDP was not retried over TCP: %+v", ans)
	}
}

// rawTransferProbe sends one unsigned AXFR request and returns the
// server's first reply, without consuming the stream. It distinguishes
// an explicit refusal (a response) from no reply or a transport error
// (an error with no response).
func rawTransferProbe(ctx context.Context, s *Server) (*dns.Msg, error) {
	m := new(dns.Msg)
	m.SetAxfr(dns.Fqdn(s.zone))
	m.RecursionDesired = false
	c := &dns.Client{Net: "tcp", Timeout: timeoutFrom(ctx)}
	conn, err := c.DialContext(ctx, s.addr)
	if err != nil {
		return nil, err
	}
	// The deferred close is post-evidence teardown: the probe has
	// already captured its reply or error, so close failures carry no
	// diagnostic (the accepted watcher tradeoff).
	defer func() { _ = conn.Close() }()
	// Raw WriteMsg/ReadMsg carry no client timeouts; bound them by the
	// context's deadline so a silent server cannot hang the probe.
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, fmt.Errorf("probe deadline: %w", err)
		}
	}
	if err := conn.WriteMsg(m); err != nil {
		return nil, err
	}
	resp, err := conn.ReadMsg()
	if err != nil {
		return nil, err
	}
	if resp.Id != m.Id {
		return nil, fmt.Errorf("probe reply id mismatch: got %d, want %d", resp.Id, m.Id)
	}
	return resp, nil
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

// refusalListener answers every DNS request with the given response code.
func refusalListener(t *testing.T, rcode int) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var mu sync.Mutex
	var handlerErr error
	serveDone := make(chan struct{})
	var serveErr error
	server := &dns.Server{
		Listener: l,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(r)
			m.Rcode = rcode
			if err := w.WriteMsg(m); err != nil {
				mu.Lock()
				handlerErr = err
				mu.Unlock()
			}
		}),
	}
	go func() {
		defer close(serveDone)
		serveErr = server.ActivateAndServe()
	}()
	t.Cleanup(func() {
		if err := server.Shutdown(); err != nil {
			t.Errorf("refusal listener shutdown: %v", err)
		}
		<-serveDone
		mu.Lock()
		defer mu.Unlock()
		if handlerErr != nil {
			t.Errorf("refusal listener handler: %v", handlerErr)
		}
		if serveErr != nil {
			t.Errorf("refusal listener serve: %v", serveErr)
		}
	})
	return l.Addr().String()
}

// silentListener accepts connections and never answers.
func silentListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	release := make(chan struct{})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				<-release
				// Teardown at cleanup: the probe closed its side or
				// is gone, so close failures carry no diagnostic.
				_ = c.Close()
			}(c)
		}
	}()
	t.Cleanup(func() {
		close(release)
		if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("silent listener cleanup: %v", err)
		}
	})
	return addr
}

// TestRawTransferProbeRefusal distinguishes an explicit server refusal
// from no reply and from a transport failure: only the refusal is
// rejection evidence.
func TestRawTransferProbeRefusal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// An explicit refusal returns a response with the refusal code.
	refused := &Server{addr: refusalListener(t, dns.RcodeRefused), zone: testZone}
	resp, err := rawTransferProbe(ctx, refused)
	if err != nil {
		t.Fatalf("probe against the refusing server: %v", err)
	}
	if resp.Rcode != dns.RcodeRefused {
		t.Fatalf("want REFUSED, got %s", dns.RcodeToString[resp.Rcode])
	}

	// No reply is a failure, not rejection evidence.
	silent := &Server{addr: silentListener(t), zone: testZone}
	pctx, pcancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer pcancel()
	if resp, err := rawTransferProbe(pctx, silent); err == nil {
		t.Fatalf("silent server produced a reply: %+v", resp)
	}

	// A transport failure is a failure, not rejection evidence.
	dead := &Server{addr: "127.0.0.1:1", zone: testZone}
	if resp, err := rawTransferProbe(ctx, dead); err == nil {
		t.Fatalf("unreachable server produced a reply: %+v", resp)
	}
}
