// Package publisher wires the pinned external-dns Service source, TXT
// registry, RFC 2136 provider and controller against the fixture server.
// It stages allocation Services into an in-memory cluster, drives
// reconciliation only through Controller.RunOnce, and records both the
// source reads the controller consumed and every signed exchange. The
// package is fixture-specific and not intended for independent reuse.
package publisher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	"sigs.k8s.io/external-dns/controller"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
	"sigs.k8s.io/external-dns/provider/rfc2136"
	"sigs.k8s.io/external-dns/registry"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
)

// Options pins the evaluated publisher configuration: the zone, fixture
// server, stable owner identity, registry prefix and watched namespace.
type Options struct {
	Zone       string
	ServerAddr string
	Key        bind.TSIGKey
	OwnerID    string
	Prefix     string
	Namespace  string
}

// Publisher wires the pinned Service source, TXT registry, RFC 2136
// provider and controller against the fixture server. Reconciliation is
// driven only through Controller.RunOnce, one pass at a time.
type Publisher struct {
	feed  *Feed
	trace *Trace
	ctl   *controller.Controller
}

// New builds the pinned pipeline. The returned Publisher owns the feed's
// informer contexts; Close cancels them.
func New(ctx context.Context, opts Options) (*Publisher, error) {
	feed, err := NewFeed(ctx, opts.Namespace, opts.OwnerID)
	if err != nil {
		return nil, err
	}
	trace := NewTrace(opts.ServerAddr, opts.Key)

	host, portStr, err := net.SplitHostPort(opts.ServerAddr)
	if err != nil {
		feed.Close()
		return nil, fmt.Errorf("parse server address: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		feed.Close()
		return nil, fmt.Errorf("parse server port: %w", err)
	}

	provider, err := rfc2136.NewRfc2136Provider(
		host, port,
		[]string{opts.Zone},
		false, opts.Key.Name, opts.Key.SecretB64, opts.Key.Algorithm,
		true,
		endpoint.NewDomainFilter([]string{opts.Zone}),
		false, 0,
		false, "", "", "",
		50,
		rfc2136.TLSConfig{},
		trace,
	)
	if err != nil {
		feed.Close()
		return nil, fmt.Errorf("build pinned provider: %w", err)
	}

	reg, err := registry.NewTXTRegistry(
		provider, opts.Prefix, "", opts.OwnerID, 0, "",
		[]string{endpoint.RecordTypeA}, nil,
		false, nil,
	)
	if err != nil {
		feed.Close()
		return nil, fmt.Errorf("build pinned registry: %w", err)
	}

	ctl := &controller.Controller{
		Source:             feed,
		Registry:           reg,
		Policy:             &plan.SyncPolicy{},
		DomainFilter:       endpoint.NewDomainFilter([]string{opts.Zone}),
		ManagedRecordTypes: []string{endpoint.RecordTypeA},
	}
	return &Publisher{feed: feed, trace: trace, ctl: ctl}, nil
}

// Feed exposes the staged Service feed for state transitions.
func (p *Publisher) Feed() *Feed { return p.feed }

// Trace exposes the recorded exchanges and transfer errors.
func (p *Publisher) Trace() *Trace { return p.trace }

// Close cancels the informer contexts and joins any transfer workers.
func (p *Publisher) Close() {
	p.trace.JoinTransfers()
	p.feed.Close()
}

// RunOnce drives exactly one reconciliation pass bounded by the given
// context's deadline — the same instant the polling loop enforces. It
// returns the pass's error, including transfer errors the provider
// would only log: a failed transfer can never yield a successful pass.
func (p *Publisher) RunOnce(ctx context.Context) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New("RunOnce requires a deadline-bound context")
	}
	p.trace.BeginPass(ctx, deadline)
	before := len(p.trace.TransferErrors())

	err := p.ctl.RunOnce(ctx)
	p.trace.JoinTransfers()

	if err != nil {
		return fmt.Errorf("reconciliation: %w", err)
	}
	if passErrs := p.trace.TransferErrors()[before:]; len(passErrs) > 0 {
		return fmt.Errorf("transfer failed during pass: %v", passErrs)
	}
	return nil
}
