package main

import (
	"context"
	"github.com/osac-project/osac/osac-observability/internal/inventory"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExporter(t *testing.T) {
	now := time.Unix(100, 0)
	store := inventory.NewStore(inventory.StoreConfig{Now: func() time.Time { return now }})
	h := handler(store, func() time.Time { return now })
	for _, path := range []string{"/metrics", "/healthz"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if strings.Contains(w.Body.String(), "owner_info") || path == "/healthz" && w.Code != 503 {
			t.Fatal(w)
		}
	}
}

type source struct{}

func (source) List(_ context.Context, k inventory.Kind) ([]inventory.Object, string, error) {
	return []inventory.Object{{Kind: k, UID: "cr", TargetObservedAt: 100, ResourceUID: "actual", HostingClusterID: "host", Tenant: "org", HasProject: true, VMNamespace: "ns", VMName: "db", Namespace: "ns", Name: "disk", HostedNamespace: "cp", HostedCluster: "guest"}}, "1", nil
}
func (source) Watch(context.Context, inventory.Kind, string) (inventory.Watch, error) {
	return idle{}, nil
}

type idle struct{}

func (idle) Stop()                              {}
func (idle) ResultChan() <-chan inventory.Event { return nil }

// Target reads stopped at t=100. A successful management relist must not
// extend either the VM or the hosted cluster observation.
func TestTargetOutage(t *testing.T) {
	for _, at := range []int64{99, 159, 160} {
		now := func() time.Time { return time.Unix(at, 0) }
		s := inventory.NewStore(inventory.StoreConfig{Source: source{}, Now: now})
		s.Run(t.Context())
		deadline := time.Now().Add(time.Second)
		for _, ok := s.Snapshot(now()); !ok; _, ok = s.Snapshot(now()) {
			if time.Now().After(deadline) {
				t.Fatal("management relist failed")
			}
			time.Sleep(time.Millisecond)
		}
		w := httptest.NewRecorder()
		handler(s, now).ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		for _, kind := range []string{"vm", "hosted_cluster"} {
			if strings.Contains(w.Body.String(), "osac_"+kind+"_owner_info") != (at == 159) {
				t.Errorf("unexpected ownership at %d: %s", at, w.Body)
			}
		}
	}
}

func TestFreshAndExpired(t *testing.T) {
	start := time.Unix(100, 0)
	s := inventory.NewStore(inventory.StoreConfig{Source: source{}, Now: func() time.Time { return start }})
	s.Run(t.Context())
	now := start.Add(time.Second)
	h := handler(s, func() time.Time { return now })
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	deadline := time.Now().Add(time.Second)
	for get("/healthz").Code != 200 {
		if time.Now().After(deadline) {
			t.Fatal("not synced")
		}
		time.Sleep(time.Millisecond)
	}
	body := get("/metrics").Body.String()
	for _, want := range []string{`osac_vm_owner_info{workload_cluster_id="host",namespace="ns",name="db"`, `osac_volume_owner_info{workload_cluster_id="host",namespace="ns",persistentvolumeclaim="disk"`, `osac_hosted_cluster_owner_info{workload_cluster_id="host",namespace="cp",hosted_cluster="guest"`, `osac_has_project="true",osac_project="",resource_uid="actual"} 1`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in %s", want, body)
		}
	}
	now = start.Add(time.Minute)
	health := get("/healthz")
	if health.Code != 503 || !strings.Contains(health.Body.String(), start.UTC().Format(time.RFC3339)) || get("/metrics").Body.Len() != 0 {
		t.Fatal("stale view served or refresh lost", health)
	}
}
