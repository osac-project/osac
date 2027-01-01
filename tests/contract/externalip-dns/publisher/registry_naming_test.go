package publisher

import (
	"fmt"
	"strings"
	"testing"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"
	"sigs.k8s.io/external-dns/provider/inmemory"

	"github.com/osac-project/osac/tests/contract/externalip-dns/txtexpect"
)

func markerNames(t *testing.T, eps []*endpoint.Endpoint) map[string]string {
	t.Helper()
	markers := map[string]string{}
	for _, ep := range eps {
		if ep.RecordType != endpoint.RecordTypeTXT {
			continue
		}
		markers[strings.TrimSuffix(ep.DNSName, ".")] = ep.Targets[0]
	}
	return markers
}

// TestRegistryNames proves the pinned registry emits exactly the marker
// names the independent derivation predicts, that each marker decodes back
// to its allocation, that distinct eligible names cannot overlap other A
// or marker names, and that the reserved near-collision really collides.
func TestRegistryNames(t *testing.T) {
	labels := []string{"web", "team-a-web", strings.Repeat("w", 48)}
	mem := inmemory.NewInMemoryProvider(inmemory.InMemoryInitZones([]string{pinZone}))
	reg := newPinnedRegistry(t, mem)

	allMarkers := map[string]string{}
	for _, label := range labels {
		fqdn := label + "." + pinZone
		wantLegacy, wantTyped, err := txtexpect.MarkerNames(fqdn, pinPrefix)
		if err != nil {
			t.Fatalf("derive markers for %q: %v", label, err)
		}
		wantLegacy = strings.TrimSuffix(wantLegacy, ".")
		wantTyped = strings.TrimSuffix(wantTyped, ".")

		ep := endpoint.NewEndpoint(fqdn, endpoint.RecordTypeA, "192.0.2.10")
		ep.Labels = map[string]string{endpoint.ResourceLabelKey: "service/ns1/svc-" + label}
		if err := reg.ApplyChanges(t.Context(), &plan.Changes{Create: []*endpoint.Endpoint{ep}}); err != nil {
			t.Fatalf("publish %q: %v", label, err)
		}

		markers := markerNames(t, providerEndpoints(t, mem))
		for want, fqdn := range map[string]string{wantLegacy: fqdn, wantTyped: fqdn} {
			value, ok := markers[want]
			if !ok {
				t.Fatalf("marker %s for %q missing; have %v", want, label, markers)
			}
			if !txtexpect.MarkerDecodesTo(want, pinPrefix, fqdn) {
				t.Errorf("marker %s does not decode to %s", want, fqdn)
			}
			h, err := txtexpect.ParseHeritage(value)
			if err != nil {
				t.Fatalf("marker %s value not parseable: %v", want, err)
			}
			if h.Owner != pinOwner {
				t.Errorf("marker %s owner: got %q, want %q", want, h.Owner, pinOwner)
			}
			if wantResource := fmt.Sprintf("service/ns1/svc-%s", label); h.Resource != wantResource {
				t.Errorf("marker %s resource: got %q, want %q", want, h.Resource, wantResource)
			}
			if existing, ok := allMarkers[want]; ok {
				t.Fatalf("marker %s shared between %q and %q", want, existing, label)
			}
			allMarkers[want] = label
		}
	}

	// The typed marker of "web" equals the legacy marker of the reserved
	// name "a-web"; the registry must refuse to own both.
	ep := endpoint.NewEndpoint("a-web."+pinZone, endpoint.RecordTypeA, "192.0.2.11")
	if !txtexpect.OwnerNameCollision("a-web", "web", pinPrefix) {
		t.Fatal("expected OwnerNameCollision(a-web, web) to predict the overlap")
	}
	if err := reg.ApplyChanges(t.Context(), &plan.Changes{Create: []*endpoint.Endpoint{ep}}); err == nil {
		t.Fatal("reserved near-collision was accepted by the registry")
	}
}
