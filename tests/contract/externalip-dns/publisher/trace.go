package publisher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/bodgit/tsig"
	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
)

// clockSkew mirrors the pinned provider's TSIG fudge window.
const clockSkew = 300

// TraceEntry is one recorded RFC 2136 exchange: the immutable request,
// the server's response and the transport error, if any. An unanswered
// update is preserved as a non-nil Err with a nil Response rather than
// being treated as accepted.
type TraceEntry struct {
	Request  *dns.Msg
	Response *dns.Msg
	Err      error
}

// Trace implements the pinned provider's actions interface with real
// signed exchanges against the fixture server. Every exchange is bounded
// by the active serial pass deadline and recorded as evidence. The
// pinned provider only logs some transfer errors and continues; the
// trace surfaces them so a pass can act on them.
type Trace struct {
	addr string
	key  bind.TSIGKey

	mu       sync.Mutex
	passCtx  context.Context
	deadline time.Time
	entries  []TraceEntry
	xferErrs []error

	workers sync.WaitGroup
}

// NewTrace builds the recording transport for the fixture server.
func NewTrace(addr string, key bind.TSIGKey) *Trace {
	return &Trace{addr: addr, key: key}
}

// BeginPass binds all subsequent exchanges to the given pass context
// and its deadline. It must be called before every reconciliation pass.
func (t *Trace) BeginPass(ctx context.Context, deadline time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ctx == nil {
		panic("Trace.BeginPass requires a pass context")
	}
	t.passCtx = ctx
	t.deadline = deadline
}

// currentPass returns the active pass context and deadline.
func (t *Trace) currentPass() (context.Context, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.deadline.IsZero() {
		panic("Trace.BeginPass must be called before the first exchange of a pass")
	}
	return t.passCtx, t.deadline
}

func (t *Trace) currentDeadline() time.Time {
	_, deadline := t.currentPass()
	return deadline
}

// Entries returns the recorded exchanges in order.
func (t *Trace) Entries() []TraceEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]TraceEntry(nil), t.entries...)
}

// TransferErrors returns every error observed on transfer streams, in
// order, including abandoned forwarding after a pass deadline.
func (t *Trace) TransferErrors() []error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]error(nil), t.xferErrs...)
}

func (t *Trace) recordTransferError(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.xferErrs = append(t.xferErrs, err)
}

// JoinTransfers blocks until every transfer worker has returned.
func (t *Trace) JoinTransfers() {
	t.workers.Wait()
}

// Deadline returns the deadline the active pass bound its exchanges to,
// or the zero time before BeginPass.
func (t *Trace) Deadline() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.deadline
}

// SendMessage signs and sends one RFC 2136 message over TCP and records
// the exchange. The caller's message is not modified. Unlike the pinned
// provider, an unanswered update is an error: an accepted write can
// never be inferred from a missing reply. The exchange is bounded by
// the pass context: ExchangeContext does not watch cancellation after
// dialing, so the connection is owned here and closed when the context
// ends.
func (t *Trace) SendMessage(m *dns.Msg) error {
	request := m.Copy()
	passCtx, deadline := t.currentPass()
	ctx, cancel := context.WithDeadline(passCtx, deadline)
	defer cancel()

	signed := m.Copy()
	if signed.IsTsig() == nil {
		// The pinned provider delegates signing to its actions for
		// updates; callers that pre-sign keep their signature.
		signed.SetTsig(dns.Fqdn(t.key.Name), dns.HmacSHA256, clockSkew, time.Now().Unix())
	}
	c := &dns.Client{Net: "tcp", Timeout: time.Until(deadline)}
	c.TsigProvider = tsig.HMAC{dns.Fqdn(t.key.Name): t.key.SecretB64}
	conn, err := c.DialContext(ctx, t.addr)
	if err != nil {
		return fmt.Errorf("update dial: %w", err)
	}
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	resp, _, err := c.ExchangeWithConnContext(ctx, signed, conn)

	entry := TraceEntry{Request: request, Err: err}
	if resp != nil {
		entry.Response = resp.Copy()
	}
	if err == nil && resp != nil && resp.Rcode != dns.RcodeSuccess {
		entry.Err = fmt.Errorf("signed update: %s", dns.RcodeToString[resp.Rcode])
	}
	if err != nil && entry.Response == nil {
		entry.Err = fmt.Errorf("no reply: %w", err)
	}
	t.mu.Lock()
	t.entries = append(t.entries, entry)
	t.mu.Unlock()
	return entry.Err
}

// IncomeTransfer performs a TSIG-signed AXFR and forwards the envelope
// stream. Errors on the stream are recorded even though the provider
// only logs them, and forwarding never outlives the pass context: the
// connection is closed when the context ends, which bounds the
// transfer's reads and releases any blocked consumer.
func (t *Trace) IncomeTransfer(m *dns.Msg, a string) (chan *dns.Envelope, error) {
	if a != "" && a != t.addr {
		return nil, fmt.Errorf("transfer address %q does not match the traced server %q", a, t.addr)
	}
	passCtx, deadline := t.currentPass()
	ctx, cancel := context.WithDeadline(passCtx, deadline)

	// The fixture always generates hmac-sha256 keys, matching the
	// pinned provider's default TSIG algorithm. The provider pre-signs
	// the AXFR request itself, so only sign when absent.
	signed := m.Copy()
	if signed.IsTsig() == nil {
		signed.SetTsig(dns.Fqdn(t.key.Name), dns.HmacSHA256, clockSkew, time.Now().Unix())
	}
	tr := new(dns.Transfer)
	tr.TsigProvider = tsig.HMAC{dns.Fqdn(t.key.Name): t.key.SecretB64}
	c := &dns.Client{Net: "tcp", Timeout: time.Until(deadline)}
	conn, err := c.DialContext(ctx, t.addr)
	if err != nil {
		cancel()
		err = fmt.Errorf("transfer dial: %w", err)
		t.recordTransferError(err)
		return nil, err
	}
	// The transfer layer resets per-read deadlines itself, so the
	// absolute bound is enforced by closing the connection at the
	// deadline.
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	tr.Conn = conn

	env, err := tr.In(signed, t.addr)
	if err != nil {
		cancel()
		// Preserve unexpected close errors alongside the setup error,
		// treating net.ErrClosed from the watcher as expected — the
		// same classification as the bind transfer helpers.
		if cerr := conn.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
			err = fmt.Errorf("transfer: %w (close: %v)", err, cerr)
		} else {
			err = fmt.Errorf("transfer: %w", err)
		}
		t.recordTransferError(err)
		return nil, err
	}
	out := make(chan *dns.Envelope)
	t.workers.Add(1)
	go func() {
		defer t.workers.Done()
		defer cancel()
		t.forwardTransfer(env, out)
	}()
	return out, nil
}

// forwardTransfer relays the envelope stream to the consumer, recording
// stream errors, and gives up forwarding once the pass context ends —
// deadline or cancellation alike: the source is then drained so no
// upstream worker is left writing and JoinTransfers cannot block past
// cancellation.
func (t *Trace) forwardTransfer(env <-chan *dns.Envelope, out chan<- *dns.Envelope) {
	defer close(out)
	passCtx, deadline := t.currentPass()
	ctx, cancel := context.WithDeadline(passCtx, deadline)
	defer cancel()
	for e := range env {
		if e.Error != nil {
			t.recordTransferError(e.Error)
		}
		select {
		case out <- e:
		case <-ctx.Done():
			for range env {
			}
			t.recordTransferError(fmt.Errorf("transfer forwarding abandoned: %w", ctx.Err()))
			return
		}
	}
}
