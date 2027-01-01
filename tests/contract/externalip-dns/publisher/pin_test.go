package publisher

import (
	"context"
	"testing"

	"sigs.k8s.io/external-dns/controller"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
	"sigs.k8s.io/external-dns/provider/inmemory"
	"sigs.k8s.io/external-dns/provider/rfc2136"
	"sigs.k8s.io/external-dns/registry"
	"sigs.k8s.io/external-dns/source"
)

// Compile-time references to the pinned constructors the harness drives.
var (
	_ = source.NewServiceSource
	_ = registry.NewTXTRegistry
	_ = rfc2136.NewRfc2136Provider
	_ = (&controller.Controller{}).RunOnce
)

const (
	pinZone   = "k4m7s.access.example.test"
	pinOwner  = "fixture-publisher"
	pinPrefix = "external-dns-"
)

func newPinnedRegistry(t *testing.T, mem *inmemory.InMemoryProvider) registry.Registry {
	t.Helper()
	reg, err := registry.NewTXTRegistry(
		mem,
		pinPrefix, "", pinOwner, 0, "",
		[]string{endpoint.RecordTypeA}, nil,
		false, nil,
	)
	if err != nil {
		t.Fatalf("NewTXTRegistry: %v", err)
	}
	return reg
}

func providerEndpoints(t *testing.T, mem *inmemory.InMemoryProvider) []*endpoint.Endpoint {
	t.Helper()
	eps, err := mem.Records(context.Background())
	if err != nil {
		t.Fatalf("provider records: %v", err)
	}
	return eps
}

func findEndpoint(eps []*endpoint.Endpoint, dnsName, recordType string) *endpoint.Endpoint {
	for _, ep := range eps {
		if ep.DNSName == dnsName && ep.RecordType == recordType {
			return ep
		}
	}
	return nil
}

// TestPinnedSyncDeletion proves the pinned registry and sync policy delete
// owned records, markers included, while the upsert-only policy never does.
func TestPinnedSyncDeletion(t *testing.T) {
	ctx := context.Background()
	mem := inmemory.NewInMemoryProvider(inmemory.InMemoryInitZones([]string{pinZone}))
	reg := newPinnedRegistry(t, mem)

	name := "web." + pinZone
	if err := reg.ApplyChanges(ctx, &plan.Changes{
		Create: []*endpoint.Endpoint{endpoint.NewEndpoint(name, endpoint.RecordTypeA, "192.0.2.10")},
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	eps := providerEndpoints(t, mem)
	legacy := findEndpoint(eps, pinPrefix+"web."+pinZone, endpoint.RecordTypeTXT)
	typed := findEndpoint(eps, pinPrefix+"a-web."+pinZone, endpoint.RecordTypeTXT)
	if legacy == nil || typed == nil {
		t.Fatalf("expected both ownership markers, got %v", eps)
	}

	current, err := reg.Records(ctx)
	if err != nil {
		t.Fatalf("registry records: %v", err)
	}
	if len(current) != 1 || current[0].DNSName != name {
		t.Fatalf("registry records: want only %s, got %v", name, current)
	}

	p := (&plan.Plan{
		Policies:       []plan.Policy{&plan.SyncPolicy{}},
		Current:        current,
		Desired:        nil,
		ManagedRecords: []string{endpoint.RecordTypeA, endpoint.RecordTypeTXT},
		OwnerID:        pinOwner,
	}).Calculate()
	if len(p.Changes.Delete) != 1 || p.Changes.Delete[0].DNSName != name {
		t.Fatalf("sync plan: want one deletion of %s, got %+v", name, p.Changes)
	}
	if err := reg.ApplyChanges(ctx, p.Changes); err != nil {
		t.Fatalf("sync apply: %v", err)
	}
	if eps := providerEndpoints(t, mem); len(eps) != 0 {
		t.Fatalf("sync deletion left %d records: %v", len(eps), eps)
	}

	// Republish, then prove the pinned upsert-only policy never deletes.
	if err := reg.ApplyChanges(ctx, &plan.Changes{
		Create: []*endpoint.Endpoint{endpoint.NewEndpoint(name, endpoint.RecordTypeA, "192.0.2.10")},
	}); err != nil {
		t.Fatalf("republish: %v", err)
	}
	current, err = reg.Records(ctx)
	if err != nil {
		t.Fatalf("registry records: %v", err)
	}
	p = (&plan.Plan{
		Policies:       []plan.Policy{&plan.UpsertOnlyPolicy{}},
		Current:        current,
		Desired:        nil,
		ManagedRecords: []string{endpoint.RecordTypeA, endpoint.RecordTypeTXT},
		OwnerID:        pinOwner,
	}).Calculate()
	if len(p.Changes.Delete) != 0 {
		t.Fatalf("upsert-only plan must not delete, got %+v", p.Changes.Delete)
	}
}
