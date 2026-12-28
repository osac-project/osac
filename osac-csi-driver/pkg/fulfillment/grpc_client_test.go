package fulfillment

import (
	"context"
	"math"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// fakeVolumesClient is a test double for the generated privatev1.VolumesClient.
// It records the last request of each type and returns canned responses/errors.
type fakeVolumesClient struct {
	createReq  *privatev1.VolumesCreateRequest
	createResp *privatev1.VolumesCreateResponse
	createErr  error

	getReq  *privatev1.VolumesGetRequest
	getResp *privatev1.VolumesGetResponse
	getErr  error

	listReq  *privatev1.VolumesListRequest
	listResp *privatev1.VolumesListResponse
	listErr  error

	deleteReq *privatev1.VolumesDeleteRequest
	deleteErr error
}

func (f *fakeVolumesClient) Create(_ context.Context, in *privatev1.VolumesCreateRequest, _ ...grpc.CallOption) (*privatev1.VolumesCreateResponse, error) {
	f.createReq = in
	return f.createResp, f.createErr
}

func (f *fakeVolumesClient) Get(_ context.Context, in *privatev1.VolumesGetRequest, _ ...grpc.CallOption) (*privatev1.VolumesGetResponse, error) {
	f.getReq = in
	return f.getResp, f.getErr
}

func (f *fakeVolumesClient) List(_ context.Context, in *privatev1.VolumesListRequest, _ ...grpc.CallOption) (*privatev1.VolumesListResponse, error) {
	f.listReq = in
	return f.listResp, f.listErr
}

func (f *fakeVolumesClient) Delete(_ context.Context, in *privatev1.VolumesDeleteRequest, _ ...grpc.CallOption) (*privatev1.VolumesDeleteResponse, error) {
	f.deleteReq = in
	return &privatev1.VolumesDeleteResponse{}, f.deleteErr
}

func (f *fakeVolumesClient) Update(_ context.Context, _ *privatev1.VolumesUpdateRequest, _ ...grpc.CallOption) (*privatev1.VolumesUpdateResponse, error) {
	return nil, nil
}

func (f *fakeVolumesClient) Signal(_ context.Context, _ *privatev1.VolumesSignalRequest, _ ...grpc.CallOption) (*privatev1.VolumesSignalResponse, error) {
	return nil, nil
}

// newTestVolume builds a proto Volume with the given fields for response fixtures.
func newTestVolume(id, name string, state privatev1.VolumeState, provider, vendorID string, proto privatev1.StorageProtocol, sizeGiB int64) *privatev1.Volume {
	md := &privatev1.Metadata{}
	md.SetName(name)
	spec := &privatev1.VolumeSpec{}
	spec.SetSizeGib(sizeGiB)
	st := &privatev1.VolumeStatus{}
	st.SetState(state)
	st.SetProvider(provider)
	st.SetVendorVolumeId(vendorID)
	st.SetProtocol(proto)
	v := &privatev1.Volume{}
	v.SetId(id)
	v.SetMetadata(md)
	v.SetSpec(spec)
	v.SetStatus(st)
	return v
}

func TestCreateVolumeMapsRequestAndResponse(t *testing.T) {
	resp := &privatev1.VolumesCreateResponse{}
	resp.SetObject(newTestVolume("vol-1", "pvc-abc", privatev1.VolumeState_VOLUME_STATE_CREATING,
		"vast", "", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 5))
	resp.GetObject().GetStatus().SetMessage("insufficient vg1 capacity")
	fake := &fakeVolumesClient{createResp: resp}
	c := &grpcVolumeClient{client: fake}

	info, err := c.CreateVolume(context.Background(), CreateVolumeParams{
		Tenant:     "tenant-a",
		Project:    "project-a",
		Tier:       "gold",
		SizeBytes:  5 * bytesPerGiB,
		AccessMode: "SINGLE_NODE_WRITER",
		PVCRef:     "pvc-abc",
		Topology: &VolumeTopology{Segments: map[string]string{
			"osac.io/node":                "worker-1",
			"topology.kubernetes.io/zone": "zone-a",
		}},
	})
	if err != nil {
		t.Fatalf("CreateVolume returned error: %v", err)
	}

	// Request mapping.
	gotObj := fake.createReq.GetObject()
	if got := gotObj.GetMetadata().GetName(); got != "pvc-abc" {
		t.Errorf("metadata.name = %q, want %q", got, "pvc-abc")
	}
	if got := gotObj.GetMetadata().GetTenant(); got != "tenant-a" {
		t.Errorf("metadata.tenant = %q, want %q", got, "tenant-a")
	}
	if got := gotObj.GetMetadata().GetProject(); got != "project-a" {
		t.Errorf("metadata.project = %q, want %q", got, "project-a")
	}
	if got := gotObj.GetSpec().GetStorageTier(); got != "gold" {
		t.Errorf("spec.storage_tier = %q, want %q", got, "gold")
	}
	if got := gotObj.GetSpec().GetSizeGib(); got != 5 {
		t.Errorf("spec.size_gib = %d, want 5", got)
	}
	if got := gotObj.GetSpec().GetAccessMode(); got != privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE {
		t.Errorf("spec.access_mode = %v, want READ_WRITE_ONCE", got)
	}
	if got := gotObj.GetSpec().GetTopology().GetSegments(); len(got) != 2 ||
		got["osac.io/node"] != "worker-1" ||
		got["topology.kubernetes.io/zone"] != "zone-a" {
		t.Errorf("spec.topology.segments = %#v, want node and zone segments", got)
	}

	// Response mapping.
	if info.ID != "vol-1" || info.Name != "pvc-abc" {
		t.Errorf("info id/name = %q/%q, want vol-1/pvc-abc", info.ID, info.Name)
	}
	if info.State != VolumeStateCreating {
		t.Errorf("info.State = %q, want CREATING", info.State)
	}
	if info.Backend != "vast" {
		t.Errorf("info.Backend = %q, want vast", info.Backend)
	}
	if info.Provider != "vast" {
		t.Errorf("info.Provider = %q, want vast", info.Provider)
	}
	if info.CapacityBytes != 5*bytesPerGiB {
		t.Errorf("info.CapacityBytes = %d, want %d", info.CapacityBytes, 5*bytesPerGiB)
	}
	if info.Message != "insufficient vg1 capacity" {
		t.Errorf("info.Message = %q, want insufficient vg1 capacity", info.Message)
	}
}

func TestCreateVolumeSetsClusterOwner(t *testing.T) {
	resp := &privatev1.VolumesCreateResponse{}
	resp.SetObject(newTestVolume("vol-2", "pvc-own", privatev1.VolumeState_VOLUME_STATE_PENDING,
		"vast", "", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1))
	fake := &fakeVolumesClient{createResp: resp}
	c := &grpcVolumeClient{client: fake}

	_, err := c.CreateVolume(context.Background(), CreateVolumeParams{
		Tenant: "t", Tier: "gold", SizeBytes: bytesPerGiB, AccessMode: "SINGLE_NODE_WRITER",
		PVCRef: "pvc-own", ClusterID: "cluster-1",
	})
	if err != nil {
		t.Fatalf("CreateVolume returned error: %v", err)
	}

	spec := fake.createReq.GetObject().GetSpec()
	if !spec.HasCluster() {
		t.Fatalf("spec.owner.cluster not set, want id cluster-1")
	}
	if got := spec.GetCluster().GetId(); got != "cluster-1" {
		t.Errorf("spec.owner.cluster.id = %q, want cluster-1", got)
	}
	if got := spec.GetCluster().GetName(); got != "" {
		t.Errorf("spec.owner.cluster.name = %q, want empty", got)
	}
	if spec.HasComputeInstance() {
		t.Errorf("spec.owner.compute_instance set, want unset")
	}
}

func TestCreateVolumeWithoutClusterIDSendsNoOwner(t *testing.T) {
	resp := &privatev1.VolumesCreateResponse{}
	resp.SetObject(newTestVolume("vol-3", "pvc-none", privatev1.VolumeState_VOLUME_STATE_PENDING,
		"vast", "", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1))
	fake := &fakeVolumesClient{createResp: resp}
	c := &grpcVolumeClient{client: fake}

	_, err := c.CreateVolume(context.Background(), CreateVolumeParams{
		Tenant: "t", Tier: "gold", SizeBytes: bytesPerGiB, AccessMode: "SINGLE_NODE_WRITER",
		PVCRef: "pvc-none",
	})
	if err != nil {
		t.Fatalf("CreateVolume returned error: %v", err)
	}

	spec := fake.createReq.GetObject().GetSpec()
	if spec.HasCluster() || spec.HasComputeInstance() {
		t.Errorf("owner set without a cluster id: cluster=%v compute_instance=%v",
			spec.GetCluster(), spec.GetComputeInstance())
	}
}

func TestVolumeInfoMapsOwnerCluster(t *testing.T) {
	owned := newTestVolume("vol-4", "pvc-o", privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
		"vast", "v-4", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1)
	owned.GetSpec().SetCluster(privatev1.ClusterLocalReference_builder{Id: "cluster-1"}.Build())
	if got := volumeToInfo(owned).OwnerClusterID; got != "cluster-1" {
		t.Errorf("OwnerClusterID = %q, want cluster-1", got)
	}

	unowned := newTestVolume("vol-5", "pvc-u", privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
		"vast", "v-5", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1)
	if got := volumeToInfo(unowned).OwnerClusterID; got != "" {
		t.Errorf("OwnerClusterID = %q, want empty for a volume with no owner", got)
	}
}

func TestCreateVolumeSetsComputeInstanceOwner(t *testing.T) {
	resp := &privatev1.VolumesCreateResponse{}
	resp.SetObject(newTestVolume("vol-2b", "pvc-vm", privatev1.VolumeState_VOLUME_STATE_PENDING,
		"vast", "", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1))
	fake := &fakeVolumesClient{createResp: resp}
	c := &grpcVolumeClient{client: fake}

	_, err := c.CreateVolume(context.Background(), CreateVolumeParams{
		Tenant: "t", Tier: "gold", SizeBytes: bytesPerGiB, AccessMode: "SINGLE_NODE_WRITER",
		PVCRef: "pvc-vm", ComputeInstanceID: "ci-1",
	})
	if err != nil {
		t.Fatalf("CreateVolume returned error: %v", err)
	}

	spec := fake.createReq.GetObject().GetSpec()
	if !spec.HasComputeInstance() {
		t.Fatalf("spec.owner.compute_instance not set, want id ci-1")
	}
	if got := spec.GetComputeInstance().GetId(); got != "ci-1" {
		t.Errorf("spec.owner.compute_instance.id = %q, want ci-1", got)
	}
	if got := spec.GetComputeInstance().GetName(); got != "" {
		t.Errorf("spec.owner.compute_instance.name = %q, want empty", got)
	}
	if spec.HasCluster() {
		t.Errorf("spec.owner.cluster set, want unset")
	}
}

func TestVolumeInfoMapsOwnerComputeInstance(t *testing.T) {
	owned := newTestVolume("vol-4b", "pvc-vm-o", privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
		"vast", "v-4b", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1)
	owned.GetSpec().SetComputeInstance(privatev1.ComputeInstanceLocalReference_builder{Id: "ci-1"}.Build())
	if got := volumeToInfo(owned).OwnerComputeInstanceID; got != "ci-1" {
		t.Errorf("OwnerComputeInstanceID = %q, want ci-1", got)
	}

	unowned := newTestVolume("vol-5b", "pvc-vm-u", privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
		"vast", "v-5b", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1)
	if got := volumeToInfo(unowned).OwnerComputeInstanceID; got != "" {
		t.Errorf("OwnerComputeInstanceID = %q, want empty for a volume with no owner", got)
	}
}

func TestCreateVolumePropagatesAlreadyExists(t *testing.T) {
	fake := &fakeVolumesClient{createErr: status.Error(codes.AlreadyExists, "dup")}
	c := &grpcVolumeClient{client: fake}

	_, err := c.CreateVolume(context.Background(), CreateVolumeParams{Tenant: "t", Tier: "gold", SizeBytes: bytesPerGiB, AccessMode: "SINGLE_NODE_WRITER", PVCRef: "pvc-x"})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("expected AlreadyExists, got %v", err)
	}
}

func TestListVolumesBuildsNameFilter(t *testing.T) {
	resp := &privatev1.VolumesListResponse{}
	resp.SetItems([]*privatev1.Volume{
		newTestVolume("vol-1", "pvc-abc", privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
			"vast", "vendor-9", privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK, 2),
	})
	fake := &fakeVolumesClient{listResp: resp}
	c := &grpcVolumeClient{client: fake}

	infos, err := c.ListVolumes(context.Background(), ListVolumesParams{NameFilter: "pvc-abc"})
	if err != nil {
		t.Fatalf("ListVolumes error: %v", err)
	}
	if got, want := fake.listReq.GetFilter(), `this.metadata.name == "pvc-abc"`; got != want {
		t.Errorf("filter = %q, want %q", got, want)
	}
	if len(infos) != 1 {
		t.Fatalf("expected 1 volume, got %d", len(infos))
	}
	if infos[0].VendorVolumeID != "vendor-9" {
		t.Errorf("VendorVolumeID = %q, want vendor-9", infos[0].VendorVolumeID)
	}
	if infos[0].Protocol != "block" {
		t.Errorf("Protocol = %q, want block", infos[0].Protocol)
	}
	if infos[0].State != VolumeStateAvailable {
		t.Errorf("State = %q, want AVAILABLE", infos[0].State)
	}
}

func TestListVolumesBuildsProjectFilterIncludingDefaultProject(t *testing.T) {
	tenant := "tenant-a"
	project := ""
	fake := &fakeVolumesClient{listResp: &privatev1.VolumesListResponse{}}
	c := &grpcVolumeClient{client: fake}

	if _, err := c.ListVolumes(context.Background(), ListVolumesParams{
		NameFilter:    "pvc-abc",
		TenantFilter:  &tenant,
		ProjectFilter: &project,
	}); err != nil {
		t.Fatalf("ListVolumes error: %v", err)
	}
	if got, want := fake.listReq.GetFilter(), `this.metadata.name == "pvc-abc" && this.metadata.tenant == "tenant-a" && this.metadata.project == ""`; got != want {
		t.Errorf("filter = %q, want %q", got, want)
	}
}

func TestListVolumesNoFilterOmitsFilter(t *testing.T) {
	fake := &fakeVolumesClient{listResp: &privatev1.VolumesListResponse{}}
	c := &grpcVolumeClient{client: fake}
	if _, err := c.ListVolumes(context.Background(), ListVolumesParams{}); err != nil {
		t.Fatalf("ListVolumes error: %v", err)
	}
	if got := fake.listReq.GetFilter(); got != "" {
		t.Errorf("expected empty filter, got %q", got)
	}
}

func TestGetAndDeleteVolumeMapIDs(t *testing.T) {
	getResp := &privatev1.VolumesGetResponse{}
	getResp.SetObject(newTestVolume("vol-7", "pvc-z", privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
		"b", "vendor-7", privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS, 1))
	fake := &fakeVolumesClient{getResp: getResp}
	c := &grpcVolumeClient{client: fake}

	info, err := c.GetVolume(context.Background(), "vol-7")
	if err != nil {
		t.Fatalf("GetVolume error: %v", err)
	}
	if fake.getReq.GetId() != "vol-7" {
		t.Errorf("get id = %q, want vol-7", fake.getReq.GetId())
	}
	if info.ID != "vol-7" {
		t.Errorf("info.ID = %q, want vol-7", info.ID)
	}

	if err := c.DeleteVolume(context.Background(), "vol-7"); err != nil {
		t.Fatalf("DeleteVolume error: %v", err)
	}
	if fake.deleteReq.GetId() != "vol-7" {
		t.Errorf("delete id = %q, want vol-7", fake.deleteReq.GetId())
	}
}

func TestGetVolumeMapsTenant(t *testing.T) {
	vol := newTestVolume("vol-8", "pvc-t", privatev1.VolumeState_VOLUME_STATE_AVAILABLE,
		"b", "vendor-8", privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK, 1)
	vol.GetMetadata().SetTenant("acme")
	getResp := &privatev1.VolumesGetResponse{}
	getResp.SetObject(vol)
	c := &grpcVolumeClient{client: &fakeVolumesClient{getResp: getResp}}

	info, err := c.GetVolume(context.Background(), "vol-8")
	if err != nil {
		t.Fatalf("GetVolume error: %v", err)
	}
	if info.Tenant != "acme" {
		t.Errorf("info.Tenant = %q, want acme", info.Tenant)
	}
}

func TestGetVolumePropagatesNotFound(t *testing.T) {
	fake := &fakeVolumesClient{getErr: status.Error(codes.NotFound, "missing")}
	c := &grpcVolumeClient{client: fake}
	if _, err := c.GetVolume(context.Background(), "nope"); status.Code(err) != codes.NotFound {
		t.Fatalf("expected NotFound, got %v", err)
	}
}

func TestBytesToGiB(t *testing.T) {
	cases := []struct {
		in   int64
		want int64
	}{
		{0, 0},
		{-1, 0},
		{1, 1},
		{bytesPerGiB, 1},
		{bytesPerGiB + 1, 2},
		{5 * bytesPerGiB, 5},
		{5*bytesPerGiB - 1, 5},
		{1 << 62, 1 << 32}, // exact: 2^62 bytes / 2^30 = 2^32 GiB
	}
	for _, tc := range cases {
		if got := bytesToGiB(tc.in); got != tc.want {
			t.Errorf("bytesToGiB(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
	// Near-max input must not overflow to a negative/zero result.
	if got := bytesToGiB(math.MaxInt64); got <= 0 {
		t.Errorf("bytesToGiB(MaxInt64) = %d, want a positive value (no overflow)", got)
	}
}

func TestGibToBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want int64
	}{
		{0, 0},
		{-1, 0},
		{1, bytesPerGiB},
		{5, 5 * bytesPerGiB},
		{math.MaxInt64, math.MaxInt64}, // clamped, no overflow
		{math.MaxInt64 / bytesPerGiB, (math.MaxInt64 / bytesPerGiB) * bytesPerGiB},
	}
	for _, tc := range cases {
		if got := gibToBytes(tc.in); got != tc.want {
			t.Errorf("gibToBytes(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestToProtoAccessMode(t *testing.T) {
	cases := map[string]privatev1.VolumeAccessMode{
		"SINGLE_NODE_WRITER":        privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
		"SINGLE_NODE_MULTI_WRITER":  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE,
		"SINGLE_NODE_SINGLE_WRITER": privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_ONCE_POD,
		"SINGLE_NODE_READER_ONLY":   privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_ONLY_MANY,
		"MULTI_NODE_READER_ONLY":    privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_ONLY_MANY,
		"MULTI_NODE_SINGLE_WRITER":  privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_MANY,
		"MULTI_NODE_MULTI_WRITER":   privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_READ_WRITE_MANY,
		"UNKNOWN":                   privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_UNSPECIFIED,
		"":                          privatev1.VolumeAccessMode_VOLUME_ACCESS_MODE_UNSPECIFIED,
	}
	for in, want := range cases {
		if got := toProtoAccessMode(in); got != want {
			t.Errorf("toProtoAccessMode(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestFromProtoStateAndProtocol(t *testing.T) {
	states := map[privatev1.VolumeState]VolumeState{
		privatev1.VolumeState_VOLUME_STATE_CREATING:    VolumeStateCreating,
		privatev1.VolumeState_VOLUME_STATE_PENDING:     VolumeStateCreating,
		privatev1.VolumeState_VOLUME_STATE_AVAILABLE:   VolumeStateAvailable,
		privatev1.VolumeState_VOLUME_STATE_DELETING:    VolumeStateDeleting,
		privatev1.VolumeState_VOLUME_STATE_DELETED:     VolumeStateDeleting,
		privatev1.VolumeState_VOLUME_STATE_FAILED:      VolumeStateError,
		privatev1.VolumeState_VOLUME_STATE_UNSPECIFIED: VolumeState(""),
	}
	for in, want := range states {
		if got := fromProtoState(in); got != want {
			t.Errorf("fromProtoState(%v) = %q, want %q", in, got, want)
		}
	}

	protocols := map[privatev1.StorageProtocol]string{
		privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS:         "nfs",
		privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK:       "block",
		privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED: "",
	}
	for in, want := range protocols {
		if got := fromProtoProtocol(in); got != want {
			t.Errorf("fromProtoProtocol(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestCreateVolumeNilObjectErrors(t *testing.T) {
	// Server returns a response with no object; the client must surface an error
	// rather than (nil, nil), which the controller's poll loop would panic on.
	fake := &fakeVolumesClient{createResp: &privatev1.VolumesCreateResponse{}}
	c := &grpcVolumeClient{client: fake}
	if _, err := c.CreateVolume(context.Background(), CreateVolumeParams{
		Tenant: "t", Tier: "gold", SizeBytes: bytesPerGiB, AccessMode: "SINGLE_NODE_WRITER", PVCRef: "pvc-x",
	}); status.Code(err) != codes.Internal {
		t.Fatalf("expected Internal error for nil object, got %v", err)
	}
}

func TestGetVolumeNilObjectErrors(t *testing.T) {
	fake := &fakeVolumesClient{getResp: &privatev1.VolumesGetResponse{}}
	c := &grpcVolumeClient{client: fake}
	if _, err := c.GetVolume(context.Background(), "vol-1"); status.Code(err) != codes.Internal {
		t.Fatalf("expected Internal error for nil object, got %v", err)
	}
}
