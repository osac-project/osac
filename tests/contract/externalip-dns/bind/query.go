package bind

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/bodgit/tsig"
	"github.com/miekg/dns"
)

// Answer is the verified result of one question asked of the server.
type Answer struct {
	Name          string
	Type          uint16
	Authoritative bool
	Truncated     bool
	Rcode         int
	Answer        []dns.RR
	Authority     []dns.RR
}

func newAnswer(m *dns.Msg, name string, qtype uint16) *Answer {
	return &Answer{
		Name:          dns.Fqdn(name),
		Type:          qtype,
		Authoritative: m.Authoritative,
		Truncated:     m.Truncated,
		Rcode:         m.Rcode,
		Answer:        m.Answer,
		Authority:     m.Ns,
	}
}

// Query asks one question with recursion disabled, retries a truncated
// UDP response over TCP within the same deadline, and errors on transport
// failures or an echoed-question mismatch.
func (s *Server) Query(ctx context.Context, name string, qtype uint16) (*Answer, error) {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	m.RecursionDesired = false

	resp, err := s.exchange(ctx, m, "udp")
	if err != nil {
		return nil, err
	}
	if resp.Truncated {
		resp, err = s.exchange(ctx, m, "tcp")
		if err != nil {
			return nil, err
		}
		if resp.Truncated {
			return nil, fmt.Errorf("query %s %s: truncated over TCP", dns.Fqdn(name), dns.TypeToString[qtype])
		}
	}
	if len(resp.Question) != 1 || resp.Question[0].Name != dns.Fqdn(name) || resp.Question[0].Qtype != qtype {
		return nil, fmt.Errorf("query %s %s: echoed question mismatch", dns.Fqdn(name), dns.TypeToString[qtype])
	}
	return newAnswer(resp, name, qtype), nil
}

func (s *Server) exchange(ctx context.Context, m *dns.Msg, net string) (*dns.Msg, error) {
	c := &dns.Client{Net: net, Timeout: timeoutFrom(ctx)}
	resp, _, err := c.ExchangeContext(ctx, m, s.addr)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// Absent proves the requested record set does not exist at the server:
// authoritative NXDOMAIN with no alias, or authoritative NOERROR with
// the requested RRset absent, no alias and no referral. Anything else
// is an error: a name that aliases elsewhere exists, whatever the
// response code says about its target.
func (a *Answer) Absent() error {
	label := fmt.Sprintf("absence %s %s", a.Name, dns.TypeToString[a.Type])
	if a.Truncated {
		return fmt.Errorf("%s: truncated response", label)
	}
	if !a.Authoritative {
		return fmt.Errorf("%s: not authoritative", label)
	}
	for _, rr := range a.Answer {
		if rr.Header().Rrtype == dns.TypeCNAME {
			return fmt.Errorf("%s: alias present", label)
		}
	}
	switch a.Rcode {
	case dns.RcodeNameError:
		return nil
	case dns.RcodeSuccess:
		for _, rr := range a.Answer {
			h := rr.Header()
			if strings.EqualFold(h.Name, a.Name) && h.Rrtype == a.Type {
				return fmt.Errorf("%s: record present", label)
			}
		}
		for _, rr := range a.Authority {
			if rr.Header().Rrtype == dns.TypeNS {
				return fmt.Errorf("%s: referral present", label)
			}
		}
		return nil
	default:
		return fmt.Errorf("%s: %s", label, dns.RcodeToString[a.Rcode])
	}
}

// SignedUpdate sends one RFC 2136 update message signed with the server's
// fixture key and errors unless the server accepts it. The caller's
// message is not modified.
func (s *Server) SignedUpdate(ctx context.Context, update *dns.Msg) error {
	update = update.Copy()
	update.SetTsig(dns.Fqdn(s.key.Name), dns.HmacSHA256, 300, time.Now().Unix())
	c := &dns.Client{Net: "tcp", Timeout: timeoutFrom(ctx)}
	c.TsigProvider = tsig.HMAC{dns.Fqdn(s.key.Name): s.key.SecretB64}
	resp, _, err := c.ExchangeContext(ctx, update, s.addr)
	if err != nil {
		return err
	}
	if resp.Rcode != dns.RcodeSuccess {
		return fmt.Errorf("signed update: %s", dns.RcodeToString[resp.Rcode])
	}
	return nil
}

// SignedTransfer performs a TSIG-signed AXFR of the server's zone. The
// transfer is bounded by the context: the connection is closed when the
// context ends or on a setup failure, and answers attached to an error
// envelope are preserved alongside the error.
func (s *Server) SignedTransfer(ctx context.Context) ([]dns.RR, error) {
	m := new(dns.Msg)
	m.SetAxfr(dns.Fqdn(s.zone))
	m.SetTsig(dns.Fqdn(s.key.Name), dns.HmacSHA256, 300, time.Now().Unix())

	tr := new(dns.Transfer)
	tr.TsigProvider = tsig.HMAC{dns.Fqdn(s.key.Name): s.key.SecretB64}
	c := &dns.Client{Net: "tcp", Timeout: timeoutFrom(ctx)}
	conn, err := c.DialContext(ctx, s.addr)
	if err != nil {
		return nil, err
	}
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-watchCtx.Done()
		_ = conn.Close()
	}()
	tr.Conn = conn
	env, err := tr.In(m, s.addr)
	if err != nil {
		// Transfer.In returns directly when writing the request fails;
		// its connection-closing reader has not started yet. The
		// cancellation watcher may already have closed the connection.
		if cerr := conn.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
			return nil, fmt.Errorf("transfer: %w (close: %v)", err, cerr)
		}
		return nil, err
	}
	var rrs []dns.RR
	var streamErr error
	for e := range env {
		// The transfer can attach answers to an error envelope; keep
		// them so callers can detect partial leaks, and drain the
		// channel so the transfer worker finishes before returning.
		rrs = append(rrs, e.RR...)
		if e.Error != nil && streamErr == nil {
			streamErr = fmt.Errorf("transfer: %w", e.Error)
		}
	}
	return rrs, streamErr
}

func timeoutFrom(ctx context.Context) time.Duration {
	d := 5 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if r := time.Until(deadline); r > 0 && r < d {
			d = r
		}
	}
	return d
}
