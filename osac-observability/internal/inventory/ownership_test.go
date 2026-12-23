package inventory

import (
	"testing"
	"time"
)

func TestOwnershipIsolation(t *testing.T) {
	a := instance("a", "", false, "ns", "database", "")
	a.HostingClusterID = "one"
	a.UID = "cr1"
	b := a
	b.HostingClusterID = "two"
	b.Tenant = "b"
	b.UID = "cr2"
	b.HasProject = true
	c := b
	c.VMName = "worker"
	c.Project = "other"
	c.UID = "cr3"
	got := map[ResourceKey]Ownership{}
	for _, o := range BuildSnapshot([]Object{a, b, c}).Ownerships() {
		got[o.Key] = o
	}
	for _, v := range []Object{a, b, c} {
		key := ResourceKey{v.HostingClusterID, "virtualmachine", "ns", v.VMName}
		o := got[key]
		if o.Tenant != v.Tenant || o.HasProject != v.HasProject || o.Project != v.Project || o.ResourceUID != "" {
			t.Fatalf("wrong attribution: %+v", got)
		}
	}
	conflict := a
	conflict.Tenant = "b"
	conflict.UID = "other"
	unplaced := c
	unplaced.HostingClusterID = ""
	if x := BuildSnapshot([]Object{a, conflict, a, unplaced}).Ownerships(); len(x) != 0 {
		t.Fatal(x)
	}
}
func TestOwnershipFreshness(t *testing.T) {
	clock := newFakeClock()
	s := newTestStore(clock)
	v := instance("a", "", false, "ns", "database", "")
	v.UID = "cr"
	v.HostingClusterID = "one"
	s.ingest(KindVolumes, nil)
	s.ingest(KindClusterOrders, nil)
	s.ingest(KindComputeInstances, []Object{v})
	snap, ok := s.Snapshot(clock.now())
	if !ok || len(snap.Ownerships()) != 1 {
		t.Fatal("missing fresh VM")
	}
	s.apply(KindComputeInstances, Event{Type: EventDelete, UID: v.UID})
	snap, _ = s.Snapshot(clock.now())
	if len(snap.Ownerships()) != 0 {
		t.Fatal("deleted VM still published")
	}
	clock.advance(31 * time.Second)
	s.apply(KindComputeInstances, Event{Type: EventAdd, Object: v})
	if _, ok = s.Snapshot(clock.now()); ok {
		t.Fatal("watch extended freshness")
	}
}
