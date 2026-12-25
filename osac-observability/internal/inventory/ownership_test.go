package inventory

import (
	"testing"
	"time"
)

// Two VMs with the same name and namespace on different hosting clusters must
// resolve to distinct organizations: the hosting cluster ID is part of the
// resource key, so neither the exporter nor the join rules can mix their
// owners. Two projects sharing one namespace stay distinct. Conflicting,
// deleted, stale and unplaced records produce no trusted attribution, and an
// absent project is distinguished from an explicit default project.
func TestOwnershipIsolation(t *testing.T) {
	a := instance("org-a", "", false, "ns", "database", "")
	a.HostingClusterID = "virt-01"
	a.TargetObservedAt = 100
	a.ResourceUID = "vm-uid-a"
	b := a
	b.HostingClusterID = "virt-02"
	b.Tenant = "org-b"
	b.ResourceUID = "vm-uid-b"
	b.HasProject = true
	b.Project = "project-x"
	c := b
	c.VMName = "worker"
	c.Project = "project-y"
	c.ResourceUID = "vm-uid-c"
	got := map[ResourceKey]Ownership{}
	for _, o := range BuildSnapshot([]Object{a, b, c}).Ownerships() {
		got[o.Key] = o
	}
	if len(got) != 3 {
		t.Fatalf("expected three ownership records, got %+v", got)
	}
	for _, v := range []Object{a, b, c} {
		key := ResourceKey{ClusterID: v.HostingClusterID, Kind: "virtualmachine", Namespace: v.VMNamespace, Name: v.VMName}
		o, ok := got[key]
		if !ok {
			t.Fatalf("missing ownership for %+v in %+v", key, got)
		}
		if o.Tenant != v.Tenant || o.HasProject != v.HasProject || o.Project != v.Project {
			t.Fatalf("wrong attribution for %+v: %+v", key, o)
		}
		if o.ResourceUID != v.ResourceUID || o.TargetObservedAt != v.TargetObservedAt {
			t.Fatalf("wrong target identity for %+v: %+v", key, o)
		}
	}
	// Same key, two different owners: both claims are suppressed.
	conflict := a
	conflict.Tenant = "org-b"
	conflict.ResourceUID = "vm-uid-other"
	if x := BuildSnapshot([]Object{a, conflict, a}).Ownerships(); len(x) != 0 {
		t.Fatalf("conflicting claims must publish nothing, got %+v", x)
	}
	// A repeat of one identical claim stays published.
	if x := BuildSnapshot([]Object{a, a}).Ownerships(); len(x) != 1 {
		t.Fatalf("duplicate identical claims must stay published once, got %+v", x)
	}
	// No hosting cluster ID observed: the placement is not trusted.
	unplaced := a
	unplaced.HostingClusterID = ""
	unplaced.ResourceUID = ""
	if x := BuildSnapshot([]Object{unplaced}).Ownerships(); len(x) != 0 {
		t.Fatalf("unplaced resource must publish nothing, got %+v", x)
	}
	// A resource with no tenant annotation contributes no claim.
	untagged := a
	untagged.Tenant = ""
	if x := BuildSnapshot([]Object{untagged}).Ownerships(); len(x) != 0 {
		t.Fatalf("unattributed resource must publish nothing, got %+v", x)
	}
}

// TestOwnershipFreshness keeps a stale snapshot from serving attribution: the
// exporter exposes nothing before the first successful sync of every kind, a
// deleted resource disappears from the next snapshot, and a watch event alone
// must not extend the freshness window past the refresh interval.
func TestOwnershipFreshness(t *testing.T) {
	clock := newFakeClock()
	s := newTestStore(clock)
	vm := instance("org-a", "project-x", true, "ns", "database", "")
	vm.UID = "ci-1"
	vm.HostingClusterID = "virt-01"
	vm.ResourceUID = "vm-uid-a"
	vm.TargetObservedAt = clock.now().Unix()

	// Cold store: no snapshot at all.
	if _, ok := s.Snapshot(clock.now()); ok {
		t.Fatal("cold store must not serve a snapshot")
	}
	s.ingest(KindVolumes, nil)
	s.ingest(KindClusterOrders, nil)
	if _, ok := s.Snapshot(clock.now()); ok {
		t.Fatal("two of three informers must not serve a snapshot")
	}
	s.ingest(KindComputeInstances, []Object{vm})
	snapshot, ok := s.Snapshot(clock.now())
	if !ok || len(snapshot.Ownerships()) != 1 {
		t.Fatal("a complete fresh sync must publish the VM's ownership")
	}

	// The target's own observation lease expires independently of the store.
	stale := snapshot.Ownerships()[0]
	clock.advance(61 * time.Second)
	if stale.Fresh(clock.now().Unix()) {
		t.Fatal("ownership must expire after its observation lease")
	}

	// A deleted resource disappears from the very next snapshot.
	clock.advance(-61 * time.Second)
	s.apply(KindComputeInstances, Event{Type: EventDelete, UID: vm.UID})
	snapshot, _ = s.Snapshot(clock.now())
	if len(snapshot.Ownerships()) != 0 {
		t.Fatal("a deleted resource must not publish ownership")
	}

	// A watch event after the refresh interval must not extend freshness.
	clock.advance(2 * time.Minute)
	s.apply(KindComputeInstances, Event{Type: EventAdd, Object: vm})
	if _, ok = s.Snapshot(clock.now()); ok {
		t.Fatal("a watch event must not extend the freshness window")
	}
}
