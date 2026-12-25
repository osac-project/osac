package publisher

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/external-dns/endpoint"
)

const (
	feedNS         = "ns1"
	feedPublisher  = "fixture-publisher"
	feedHostname   = "web." + pinZone
	feedIPv4       = "192.0.2.10"
	feedIPv4Other  = "192.0.2.11"
	publisherLabel = "osac.openshift.io/dns-publisher"
)

func spec(name, uid, allocation, hostname, target string) ServiceSpec {
	return ServiceSpec{
		Namespace:  feedNS,
		Name:       name,
		UID:        uid,
		Allocation: allocation,
		Hostname:   hostname,
		Target:     target,
	}
}

func mustFeed(t *testing.T) *Feed {
	t.Helper()
	f, err := NewFeed(context.Background(), feedNS, feedPublisher)
	if err != nil {
		t.Fatalf("NewFeed: %v", err)
	}
	t.Cleanup(f.Close)
	return f
}

func setupCtx(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func singleEndpoint(t *testing.T, f *Feed) *endpoint.Endpoint {
	t.Helper()
	eps, err := f.Endpoints(context.Background())
	if err != nil {
		t.Fatalf("Endpoints: %v", err)
	}
	if len(eps) != 1 {
		t.Fatalf("want exactly one endpoint, got %v", eps)
	}
	return eps[0]
}

func TestSourceTransitions(t *testing.T) {
	f := mustFeed(t)
	ctx, cancel := setupCtx(t)
	defer cancel()

	// An unannotated protected Service produces no endpoint.
	if err := f.Stage(ctx, spec("svc-a", "uid-a", "alloc-a", "", "")); err != nil {
		t.Fatalf("stage unannotated: %v", err)
	}
	eps, err := f.Endpoints(ctx)
	if err != nil {
		t.Fatalf("Endpoints: %v", err)
	}
	if len(eps) != 0 {
		t.Fatalf("unannotated service produced endpoints: %v", eps)
	}

	// The annotated Service produces exactly one A endpoint with the
	// exact hostname, IPv4 and resource label.
	if err := f.Stage(ctx, spec("svc-a", "uid-a", "alloc-a", feedHostname, feedIPv4)); err != nil {
		t.Fatalf("stage annotated: %v", err)
	}
	ep := singleEndpoint(t, f)
	if ep.DNSName != feedHostname || ep.RecordType != endpoint.RecordTypeA {
		t.Fatalf("endpoint identity: %+v", ep)
	}
	if len(ep.Targets) != 1 || ep.Targets[0] != feedIPv4 {
		t.Fatalf("endpoint targets: %+v", ep.Targets)
	}
	resource := ep.Labels[endpoint.ResourceLabelKey]
	if resource != "service/"+feedNS+"/svc-a" {
		t.Fatalf("resource label: %q", resource)
	}
	if alloc, ok := f.Allocation(resource); !ok || alloc != "alloc-a" {
		t.Fatalf("allocation correlation for %q: (%q, %v)", resource, alloc, ok)
	}

	// A replacement Service with the same hostname and IPv4 but a
	// distinct name and UID becomes the sole endpoint.
	if err := f.Stage(ctx, spec("svc-b", "uid-b", "alloc-b", feedHostname, feedIPv4)); err != nil {
		t.Fatalf("stage replacement: %v", err)
	}
	ep = singleEndpoint(t, f)
	resource = ep.Labels[endpoint.ResourceLabelKey]
	if resource != "service/"+feedNS+"/svc-b" {
		t.Fatalf("replacement resource label: %q", resource)
	}
	if alloc, ok := f.Allocation(resource); !ok || alloc != "alloc-b" {
		t.Fatalf("replacement allocation: (%q, %v)", alloc, ok)
	}

	// Removing every Service empties the feed.
	if err := f.Stage(ctx); err != nil {
		t.Fatalf("stage empty: %v", err)
	}
	eps, err = f.Endpoints(ctx)
	if err != nil {
		t.Fatalf("Endpoints: %v", err)
	}
	if len(eps) != 0 {
		t.Fatalf("staged-down feed still has endpoints: %v", eps)
	}
}

func TestSourceFilters(t *testing.T) {
	f := mustFeed(t)
	ctx, cancel := setupCtx(t)
	defer cancel()

	// Wrong label.
	if err := f.StageLabeled(ctx, map[string]string{"unrelated": "label"},
		spec("svc-a", "uid-a", "alloc-a", feedHostname, feedIPv4)); err != nil {
		t.Fatalf("stage wrong-label: %v", err)
	}
	eps, err := f.Endpoints(ctx)
	if err != nil {
		t.Fatalf("Endpoints: %v", err)
	}
	if len(eps) != 0 {
		t.Fatalf("wrong-label service produced endpoints: %v", eps)
	}

	// Wrong type (not ClusterIP).
	if err := f.StageTyped(ctx, corev1.ServiceTypeLoadBalancer,
		spec("svc-a", "uid-a", "alloc-a", feedHostname, feedIPv4)); err != nil {
		t.Fatalf("stage wrong-type: %v", err)
	}
	eps, err = f.Endpoints(ctx)
	if err != nil {
		t.Fatalf("Endpoints: %v", err)
	}
	if len(eps) != 0 {
		t.Fatalf("wrong-type service produced endpoints: %v", eps)
	}

	// Foreign namespace.
	foreign := spec("svc-a", "uid-a", "alloc-a", feedHostname, feedIPv4)
	foreign.Namespace = "other-ns"
	if err := f.StageForeign(ctx, foreign); err != nil {
		t.Fatalf("stage foreign-namespace: %v", err)
	}
	eps, err = f.Endpoints(ctx)
	if err != nil {
		t.Fatalf("Endpoints: %v", err)
	}
	if len(eps) != 0 {
		t.Fatalf("foreign-namespace service produced endpoints: %v", eps)
	}
}

func ep1(dns, target, resource string) *endpoint.Endpoint {
	ep := endpoint.NewEndpoint(dns, endpoint.RecordTypeA, target)
	ep.Labels = map[string]string{endpoint.ResourceLabelKey: resource}
	return ep
}

func TestLastReadIsolation(t *testing.T) {
	f := mustFeed(t)
	ctx, cancel := setupCtx(t)
	defer cancel()

	if err := f.Stage(ctx, spec("svc-a", "uid-a", "alloc-a", feedHostname, feedIPv4)); err != nil {
		t.Fatalf("stage: %v", err)
	}
	eps, err := f.Endpoints(ctx)
	if err != nil || len(eps) != 1 {
		t.Fatalf("Endpoints: %v %v", eps, err)
	}

	// Mutating the returned endpoints must not change the record.
	eps[0].Labels["tampered"] = "yes"
	eps[0].Targets[0] = "0.0.0.0"
	last := f.LastRead()
	if last[0].Labels["tampered"] != "" || last[0].Labels[endpoint.ResourceLabelKey] != "service/"+feedNS+"/svc-a" {
		t.Fatalf("recorded labels were mutated: %v", last[0].Labels)
	}
	if len(last[0].Targets) != 1 || last[0].Targets[0] != feedIPv4 {
		t.Fatalf("recorded targets were mutated: %v", last[0].Targets)
	}

	// Mutating the copy returned by LastRead must not change the record.
	last[0].Targets[0] = "1.1.1.1"
	if again := f.LastRead(); again[0].Targets[0] != feedIPv4 {
		t.Fatalf("LastRead copy aliases the record: %v", again[0].Targets)
	}
}

func TestValidateFirstRead(t *testing.T) {
	want := []ExpectedEndpoint{
		{DNSName: feedHostname, RecordType: endpoint.RecordTypeA, Target: feedIPv4, Resource: "service/ns1/svc-new"},
	}

	exact := []*endpoint.Endpoint{ep1(feedHostname, feedIPv4, "service/ns1/svc-new")}
	if err := ValidateFirstRead(exact, want); err != nil {
		t.Fatalf("exact read rejected: %v", err)
	}

	tests := []struct {
		name   string
		got    []*endpoint.Endpoint
		substr string
	}{
		{"empty read", nil, "empty"},
		{"stale read", []*endpoint.Endpoint{ep1(feedHostname, feedIPv4, "service/ns1/svc-old")}, "svc-old"},
		{
			"mixed read",
			[]*endpoint.Endpoint{ep1(feedHostname, feedIPv4, "service/ns1/svc-old"), ep1(feedHostname, feedIPv4, "service/ns1/svc-new")},
			"unexpected resource",
		},
		{"wrong target", []*endpoint.Endpoint{ep1(feedHostname, feedIPv4Other, "service/ns1/svc-new")}, feedIPv4Other},
		{"wrong name", []*endpoint.Endpoint{ep1("other."+pinZone, feedIPv4, "service/ns1/svc-new")}, "other." + pinZone},
	}
	for _, tc := range tests {
		err := ValidateFirstRead(tc.got, want)
		if err == nil {
			t.Errorf("%s: expected rejection", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.substr) {
			t.Errorf("%s: error %q does not mention %q", tc.name, err.Error(), tc.substr)
		}
	}
}

func TestStageWaitsForVisibility(t *testing.T) {
	f := mustFeed(t)
	// A tiny setup budget proves Stage waits for the source cache, not
	// for the checkpoint: staging annotated services must converge fast.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := range 20 {
		name := "svc-" + string(rune('a'+i))
		if err := f.Stage(ctx, spec(name, "uid-"+name, "alloc-"+name, feedHostname, feedIPv4)); err != nil {
			t.Fatalf("stage %s: %v", name, err)
		}
		if ep := singleEndpoint(t, f); !strings.HasSuffix(ep.Labels[endpoint.ResourceLabelKey], name) {
			t.Fatalf("staged %s but source shows %+v", name, ep)
		}
	}
}

// TestStageBoundedBySetupContext proves staging waits are bounded by the
// caller's setup context, separately from any checkpoint deadline.
func TestStageBoundedBySetupContext(t *testing.T) {
	f := mustFeed(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.Stage(ctx, spec("svc-a", "uid-a", "alloc-a", feedHostname, feedIPv4)); err == nil {
		t.Fatal("staging with an expired setup context must fail, not block")
	}
}

// cancellingSource cancels its context during Endpoints and returns a
// matching read anyway.
type cancellingSource struct {
	cancel context.CancelFunc
}

func (s *cancellingSource) Endpoints(ctx context.Context) ([]*endpoint.Endpoint, error) {
	s.cancel()
	return nil, nil
}

func (s *cancellingSource) AddEventHandler(ctx context.Context, handler func()) {}

// TestWaitVisibleRejectsCancelledRead proves a matching read that
// completed after cancellation never counts as staged visibility.
func TestWaitVisibleRejectsCancelledRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &Feed{src: &cancellingSource{cancel: cancel}}
	if err := f.waitVisible(ctx, nil, 0); err == nil {
		t.Fatal("a matching read completed after cancellation must be rejected")
	}
}

// TestNewRejectsInvalidServerAddress proves the constructor validates the
// fixture server address before building the pipeline.
func TestNewRejectsInvalidServerAddress(t *testing.T) {
	if _, err := New(context.Background(), Options{
		Zone:       pinZone,
		ServerAddr: "no-port-here",
		Key:        testKey(),
		OwnerID:    pinOwner,
		Prefix:     pinPrefix,
		Namespace:  feedNS,
	}); err == nil {
		t.Fatal("an address without a port must fail construction")
	}
}
