package publisher

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
)

func testKey() bind.TSIGKey {
	return bind.TSIGKey{Name: "trace-test-key", Algorithm: "hmac-sha256", SecretB64: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}
}

func updateMsg(t *testing.T, zone string) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetUpdate(dns.Fqdn(zone))
	rr, err := dns.NewRR("record." + zone + ". 60 IN A 192.0.2.1")
	if err != nil {
		t.Fatalf("parse RR: %v", err)
	}
	m.Insert([]dns.RR{rr})
	return m
}

// noReplyListener accepts TCP connections and closes them without any
// DNS reply.
func noReplyListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("listener cleanup: %v", err)
		}
	})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			// The peer may already be gone; close errors here are
			// expected and not test failures.
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

// stallListener accepts TCP connections and never answers.
func stallListener(t *testing.T, release chan struct{}) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("listener cleanup: %v", err)
		}
	})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				<-release
				// The peer may already be gone; close errors here
				// are expected and not test failures.
				_ = c.Close()
			}(c)
		}
	}()
	return l.Addr().String()
}

func TestSendMessageRejectsMissingReplies(t *testing.T) {
	tr := NewTrace(noReplyListener(t), testKey())
	tr.BeginPass(time.Now().Add(5 * time.Second))

	err := tr.SendMessage(updateMsg(t, pinZone))
	if err == nil {
		t.Fatal("missing reply must be an error")
	}
	entries := tr.Entries()
	if len(entries) != 1 {
		t.Fatalf("want one recorded entry, got %d", len(entries))
	}
	if entries[0].Err == nil || entries[0].Response != nil {
		t.Fatalf("entry must preserve the failure without a response: %+v", entries[0])
	}
	if strings.Contains(entries[0].Err.Error(), testKey().SecretB64) {
		t.Fatal("credential material must not appear in errors")
	}
}

func TestSendMessageBoundedByPassDeadline(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	tr := NewTrace(stallListener(t, release), testKey())
	tr.BeginPass(time.Now().Add(300 * time.Millisecond))
	start := time.Now()
	if err := tr.SendMessage(updateMsg(t, pinZone)); err == nil {
		t.Fatal("stalled send must fail")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("send not bounded by the pass deadline: %s", elapsed)
	}
}

func TestTransferFailure(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	addr := stallListener(t, release)
	tr := NewTrace(addr, testKey())
	tr.BeginPass(time.Now().Add(300 * time.Millisecond))

	m := new(dns.Msg)
	m.SetAxfr(dns.Fqdn(pinZone))
	start := time.Now()
	env, err := tr.IncomeTransfer(m, addr)
	if err != nil {
		// Expiry during transfer setup is a synchronous failure and an
		// equally valid bounded outcome.
		if len(tr.TransferErrors()) == 0 {
			t.Fatalf("synchronous transfer failure not recorded: %v", err)
		}
	} else {
		for e := range env {
			_ = e
		}
	}
	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Fatalf("stalled transfer not bounded by the pass deadline: %s", elapsed)
	}
	if got := tr.TransferErrors(); len(got) == 0 {
		t.Fatal("stalled transfer produced no recorded error")
	}
	// Every worker must have returned by the time the stream ends.
	done := make(chan struct{})
	go func() {
		tr.JoinTransfers()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("transfer worker still running well after the pass deadline")
	}
}

func TestTransferDialFailure(t *testing.T) {
	// A port with no listener at all: the dial itself fails.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	// Close the just-opened listener so the port refuses dials.
	if err := l.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}

	tr := NewTrace(addr, testKey())
	tr.BeginPass(time.Now().Add(5 * time.Second))
	m := new(dns.Msg)
	m.SetAxfr(dns.Fqdn(pinZone))
	if _, err := tr.IncomeTransfer(m, addr); err == nil {
		t.Fatal("dial failure must be an error")
	}
	if got := tr.TransferErrors(); len(got) == 0 || !strings.Contains(got[0].Error(), "transfer dial") {
		t.Fatalf("dial failure not recorded: %v", got)
	}
}

func TestForwardTransferRecordsErrors(t *testing.T) {
	rr, err := dns.NewRR("record." + pinZone + ". 60 IN A 192.0.2.1")
	if err != nil {
		t.Fatalf("parse RR: %v", err)
	}
	env := make(chan *dns.Envelope, 3)
	env <- &dns.Envelope{RR: []dns.RR{rr}}
	env <- &dns.Envelope{Error: errors.New("truncated")}
	close(env)

	tr := NewTrace("unused", testKey())
	tr.BeginPass(time.Now().Add(5 * time.Second))
	out := make(chan *dns.Envelope)
	done := make(chan struct{})
	go func() {
		tr.forwardTransfer(env, out)
		close(done)
	}()

	forwarded, errorsSeen := 0, 0
	for e := range out {
		if e.Error != nil {
			errorsSeen++
			continue
		}
		forwarded++
	}
	<-done

	if forwarded != 1 {
		t.Errorf("want one forwarded envelope, got %d", forwarded)
	}
	if errorsSeen != 1 {
		t.Errorf("want the error envelope forwarded too, got %d", errorsSeen)
	}
	if got := tr.TransferErrors(); len(got) == 0 || !strings.Contains(got[0].Error(), "truncated") {
		t.Fatalf("transfer error not recorded: %v", got)
	}
}

func TestForwardTransferExpiry(t *testing.T) {
	// A consumer that never drains the forwarded channel: the wrapper
	// must stop writing by the pass deadline, drain the producer and
	// surface the abandonment as an error.
	rr, err := dns.NewRR("record." + pinZone + ". 60 IN A 192.0.2.1")
	if err != nil {
		t.Fatalf("parse RR: %v", err)
	}
	env := make(chan *dns.Envelope, 1)
	env <- &dns.Envelope{RR: []dns.RR{rr}}
	close(env)

	tr := NewTrace("unused", testKey())
	tr.BeginPass(time.Now().Add(150 * time.Millisecond))
	out := make(chan *dns.Envelope)
	done := make(chan struct{})
	go func() {
		tr.forwardTransfer(env, out)
		close(done)
	}()

	// Never drain out; wait for the wrapper to give up.
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("transfer worker still running well after the pass deadline")
	}
	// The producer side must be drained so upstream workers can finish.
	if _, open := <-env; open {
		t.Fatal("source channel not drained after expiry")
	}
	if got := tr.TransferErrors(); len(got) == 0 || !strings.Contains(got[0].Error(), "deadline") {
		t.Fatalf("abandonment not recorded: %v", got)
	}
}
