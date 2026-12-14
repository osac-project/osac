package publisher

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/source"
)

// Annotations the pinned Service source consumes for allocation feeds.
const (
	HostnameAnnotation = "external-dns.alpha.kubernetes.io/hostname"
	TargetAnnotation   = "external-dns.alpha.kubernetes.io/target"
	PublisherLabel     = "osac.openshift.io/dns-publisher"
)

// ServiceSpec describes one staged allocation Service.
type ServiceSpec struct {
	Namespace  string
	Name       string
	UID        string
	Allocation string
	Hostname   string
	Target     string
}

// Resource returns the external-dns resource label for the Service.
func (s ServiceSpec) Resource() string {
	return "service/" + s.Namespace + "/" + s.Name
}

// ExpectedEndpoint is one DNS endpoint the publisher must read from the
// staged Services.
type ExpectedEndpoint struct {
	DNSName    string
	RecordType string
	Target     string
	Resource   string
}

// Feed stages allocation Services into an in-memory cluster and wraps
// the pinned Service source so the suite observes exactly what
// reconciliation reads. It implements source.Source.
type Feed struct {
	namespace   string
	publisherID string
	client      *fake.Clientset
	src         source.Source
	cancel      context.CancelFunc

	mu     sync.Mutex
	last   []*endpoint.Endpoint
	specs  map[string]ServiceSpec
	events int
}

// NewFeed builds the in-memory cluster and the pinned Service source
// selecting ClusterIP Services carrying the publisher label and
// accepting hostname annotations.
func NewFeed(ctx context.Context, namespace, publisherID string) (*Feed, error) {
	fctx, cancel := context.WithCancel(ctx)
	selector := labels.SelectorFromSet(labels.Set{PublisherLabel: publisherID})
	client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}})
	src, err := source.NewServiceSource(
		fctx, client, namespace,
		"", "", false, "",
		false, false, false,
		[]string{string(corev1.ServiceTypeClusterIP)},
		false, selector, false,
	)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("build pinned service source: %w", err)
	}
	feed := &Feed{
		namespace:   namespace,
		publisherID: publisherID,
		client:      client,
		src:         src,
		cancel:      cancel,
		specs:       map[string]ServiceSpec{},
	}
	feed.initEventTracking(fctx)
	return feed, nil
}

// initEventTracking registers an informer event handler so staging can
// wait for the informer store — not just the endpoint projection — to
// process each operation.
func (f *Feed) initEventTracking(ctx context.Context) {
	f.src.AddEventHandler(ctx, func() {
		f.mu.Lock()
		f.events++
		f.mu.Unlock()
	})
}

func (f *Feed) eventCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.events
}

// Close cancels the informer contexts backing the source.
func (f *Feed) Close() {
	f.cancel()
}

// Endpoints reads through to the pinned source and records the result
// the caller — the controller — actually consumed, before registry
// adjustment can mutate it.
func (f *Feed) Endpoints(ctx context.Context) ([]*endpoint.Endpoint, error) {
	eps, err := f.src.Endpoints(ctx)
	recorded := make([]*endpoint.Endpoint, len(eps))
	for i, ep := range eps {
		recorded[i] = cloneEndpoint(ep)
	}
	f.mu.Lock()
	f.last = recorded
	f.mu.Unlock()
	return eps, err
}

// LastRead returns an independent copy of the endpoints the most recent
// Endpoints call returned.
func (f *Feed) LastRead() []*endpoint.Endpoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*endpoint.Endpoint, len(f.last))
	for i, ep := range f.last {
		out[i] = cloneEndpoint(ep)
	}
	return out
}

// cloneEndpoint copies an endpoint deeply enough that later in-place
// mutation of the original cannot change the recorded evidence.
func cloneEndpoint(ep *endpoint.Endpoint) *endpoint.Endpoint {
	if ep == nil {
		return nil
	}
	c := &endpoint.Endpoint{
		DNSName:          ep.DNSName,
		Targets:          slices.Clone(ep.Targets),
		RecordType:       ep.RecordType,
		SetIdentifier:    ep.SetIdentifier,
		RecordTTL:        ep.RecordTTL,
		Labels:           make(map[string]string, len(ep.Labels)),
		ProviderSpecific: slices.Clone(ep.ProviderSpecific),
	}
	for k, v := range ep.Labels {
		c.Labels[k] = v
	}
	return c
}

// Allocation maps an external-dns resource label back to the staged
// allocation identity that owns it.
func (f *Feed) Allocation(resource string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	spec, ok := f.specs[resource]
	return spec.Allocation, ok
}

// AddEventHandler passes through to the pinned source's handler hook.
func (f *Feed) AddEventHandler(ctx context.Context, handler func()) {
	f.src.AddEventHandler(ctx, handler)
}

// Stage replaces the staged Services and returns only once the pinned
// source reflects exactly the endpoints derived from the specs. The
// context bounds the cache-preparation wait, separately from any
// checkpoint deadline.
func (f *Feed) Stage(ctx context.Context, services ...ServiceSpec) error {
	return f.apply(ctx, nil, corev1.ServiceTypeClusterIP, services, ExpectEndpoints(services...))
}

// StageLabeled proves the label selector: the Services first become
// visible under the publisher label, then the overriding labels are
// applied and the stage returns once the source yields nothing.
func (f *Feed) StageLabeled(ctx context.Context, svcLabels map[string]string, services ...ServiceSpec) error {
	if err := f.apply(ctx, nil, corev1.ServiceTypeClusterIP, services, ExpectEndpoints(services...)); err != nil {
		return err
	}
	return f.update(ctx, svcLabels, corev1.ServiceTypeClusterIP, services, nil)
}

// StageTyped proves the ClusterIP type filter using the same two-phase
// pattern as StageLabeled.
func (f *Feed) StageTyped(ctx context.Context, svcType corev1.ServiceType, services ...ServiceSpec) error {
	if err := f.apply(ctx, nil, corev1.ServiceTypeClusterIP, services, ExpectEndpoints(services...)); err != nil {
		return err
	}
	return f.update(ctx, nil, svcType, services, nil)
}

// StageForeign stages Services outside the watched namespace and returns
// once the source settles; the namespace filter keeps them invisible.
func (f *Feed) StageForeign(ctx context.Context, services ...ServiceSpec) error {
	return f.apply(ctx, nil, corev1.ServiceTypeClusterIP, services, nil)
}

func (f *Feed) apply(ctx context.Context, svcLabels map[string]string, svcType corev1.ServiceType, services []ServiceSpec, want []ExpectedEndpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	base := f.eventCount()
	existing, err := f.client.CoreV1().Services(f.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	expectedEvents := len(existing.Items)
	for _, svc := range existing.Items {
		if err := f.client.CoreV1().Services(f.namespace).Delete(ctx, svc.Name, metav1.DeleteOptions{}); err != nil {
			return err
		}
	}
	for _, spec := range services {
		if spec.Namespace != f.namespace {
			if _, err := f.client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: spec.Namespace}}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
				return err
			}
		} else {
			expectedEvents++
		}
		if _, err := f.client.CoreV1().Services(spec.Namespace).Create(ctx, serviceFor(spec, svcLabels, svcType, f.publisherID), metav1.CreateOptions{}); err != nil {
			return err
		}
	}
	f.recordSpecs(services)
	return f.waitVisible(ctx, want, base+expectedEvents)
}

func (f *Feed) update(ctx context.Context, svcLabels map[string]string, svcType corev1.ServiceType, services []ServiceSpec, want []ExpectedEndpoint) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	base := f.eventCount()
	expectedEvents := 0
	for _, spec := range services {
		if spec.Namespace == f.namespace {
			expectedEvents++
		}
		if _, err := f.client.CoreV1().Services(spec.Namespace).Update(ctx, serviceFor(spec, svcLabels, svcType, f.publisherID), metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	return f.waitVisible(ctx, want, base+expectedEvents)
}

func (f *Feed) recordSpecs(services []ServiceSpec) {
	specs := make(map[string]ServiceSpec, len(services))
	for _, spec := range services {
		specs[spec.Resource()] = spec
	}
	f.mu.Lock()
	f.specs = specs
	f.mu.Unlock()
}

// waitVisible blocks until the informer has processed the expected
// number of staging events and the raw source returns exactly the
// expected endpoints. A nil expectation means the source must yield
// nothing. A cancelled context never accepts staged visibility.
func (f *Feed) waitVisible(ctx context.Context, want []ExpectedEndpoint, minEvents int) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var last []*endpoint.Endpoint
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("staged state not visible to the source: %w (last read: %v, last error: %v)", err, last, lastErr)
		}
		if f.eventCount() >= minEvents {
			got, err := f.src.Endpoints(ctx)
			if err != nil {
				lastErr = err
			} else {
				last = got
				if ValidateFirstRead(got, want) == nil {
					// A read that completed after cancellation must
					// not count as visible, whatever it returned.
					if err := ctx.Err(); err != nil {
						return fmt.Errorf("staged state not visible to the source: %w (last read: %v, last error: %v)", err, last, lastErr)
					}
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("staged state not visible to the source: %w (last read: %v, last error: %v)", ctx.Err(), last, lastErr)
		case <-ticker.C:
		}
	}
}

func serviceFor(spec ServiceSpec, svcLabels map[string]string, svcType corev1.ServiceType, publisherID string) *corev1.Service {
	if svcLabels == nil {
		svcLabels = map[string]string{PublisherLabel: publisherID}
	}
	annotations := map[string]string{}
	if spec.Hostname != "" {
		annotations[HostnameAnnotation] = spec.Hostname
	}
	if spec.Target != "" {
		annotations[TargetAnnotation] = spec.Target
	}
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   spec.Namespace,
			Name:        spec.Name,
			UID:         types.UID(spec.UID),
			Annotations: annotations,
			Labels:      svcLabels,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "osac.openshift.io/v1alpha1",
				Kind:       "ExternalIP",
				Name:       "eip-" + spec.Name,
				UID:        types.UID(spec.Allocation),
			}},
		},
		Spec: corev1.ServiceSpec{
			Type:      svcType,
			ClusterIP: corev1.ClusterIPNone,
		},
	}
}

// ExpectEndpoints derives the DNS endpoints the staged Services must
// yield, independently of the source implementation.
func ExpectEndpoints(services ...ServiceSpec) []ExpectedEndpoint {
	var want []ExpectedEndpoint
	for _, spec := range services {
		if spec.Hostname == "" || spec.Target == "" {
			continue
		}
		want = append(want, ExpectedEndpoint{
			DNSName:    strings.TrimSuffix(spec.Hostname, "."),
			RecordType: endpoint.RecordTypeA,
			Target:     spec.Target,
			Resource:   spec.Resource(),
		})
	}
	sort.Slice(want, func(i, j int) bool { return want[i].key() < want[j].key() })
	return want
}

func (e ExpectedEndpoint) key() string {
	return fmt.Sprintf("%s|%s|%s|%s", e.DNSName, e.RecordType, e.Target, e.Resource)
}

func endpointKey(ep *endpoint.Endpoint) string {
	return fmt.Sprintf("%s|%s|%s|%s", ep.DNSName, ep.RecordType, strings.Join(ep.Targets, ","), ep.Labels[endpoint.ResourceLabelKey])
}

// ValidateFirstRead proves the endpoints the first reconciliation pass
// consumed match the staged intent exactly. A stale, empty, mixed or
// off-target read is rejected even if a later read would converge.
func ValidateFirstRead(got []*endpoint.Endpoint, want []ExpectedEndpoint) error {
	if len(got) == 0 {
		if len(want) == 0 {
			return nil
		}
		return fmt.Errorf("empty first read, want %d endpoint(s)", len(want))
	}
	wantSet := make(map[string]ExpectedEndpoint, len(want))
	for _, w := range want {
		wantSet[w.key()] = w
	}
	gotSet := map[string]struct{}{}
	for _, ep := range got {
		k := endpointKey(ep)
		gotSet[k] = struct{}{}
		if _, ok := wantSet[k]; !ok {
			return fmt.Errorf("unexpected resource %s in first read: endpoint %s", ep.Labels[endpoint.ResourceLabelKey], k)
		}
	}
	for _, w := range want {
		if _, ok := gotSet[w.key()]; !ok {
			return fmt.Errorf("missing expected endpoint %s", w.key())
		}
	}
	return nil
}
