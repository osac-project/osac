package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type computeDiskTestVolumes struct {
	privatev1.VolumesClient
	records map[string]*privatev1.Volume
	create  func(*privatev1.Volume) error
	list    func(*privatev1.VolumesListRequest) []*privatev1.Volume
}

func (c *computeDiskTestVolumes) Create(_ context.Context, req *privatev1.VolumesCreateRequest, _ ...grpc.CallOption) (*privatev1.VolumesCreateResponse, error) {
	volume := proto.Clone(req.GetObject()).(*privatev1.Volume)
	name := volume.GetMetadata().GetName()
	if _, ok := c.records[name]; ok {
		return nil, status.Error(codes.AlreadyExists, "duplicate Volume name")
	}
	volume.SetId("id-" + name)
	if c.create != nil {
		if err := c.create(volume); err != nil {
			return nil, err
		}
	}
	c.records[name] = volume
	return privatev1.VolumesCreateResponse_builder{Object: volume}.Build(), nil
}

func (c *computeDiskTestVolumes) List(_ context.Context, req *privatev1.VolumesListRequest, _ ...grpc.CallOption) (*privatev1.VolumesListResponse, error) {
	var items []*privatev1.Volume
	if c.list != nil {
		items = c.list(req)
	} else {
		for name, volume := range c.records {
			if strings.Contains(req.GetFilter(), fmt.Sprintf("this.metadata.name == %q", name)) {
				items = append(items, volume)
			}
		}
	}
	return privatev1.VolumesListResponse_builder{Items: items, Size: int32(len(items)), Total: int32(len(items))}.Build(), nil
}

func (c *computeDiskTestVolumes) Get(_ context.Context, req *privatev1.VolumesGetRequest, _ ...grpc.CallOption) (*privatev1.VolumesGetResponse, error) {
	for _, volume := range c.records {
		if volume.GetId() == req.GetId() {
			return privatev1.VolumesGetResponse_builder{Object: volume}.Build(), nil
		}
	}
	return nil, status.Error(codes.NotFound, "no such Volume")
}

type computeDiskTestInstances struct {
	privatev1.ComputeInstancesClient
	tenant       string
	project      string
	saved        []*privatev1.ComputeInstanceVolume
	savedByID    map[string][]*privatev1.ComputeInstanceVolume
	update       func(*privatev1.ComputeInstancesUpdateRequest) error
	lookupTenant func(context.Context, string) (string, error)
}

func (c *computeDiskTestInstances) Get(ctx context.Context, req *privatev1.ComputeInstancesGetRequest, _ ...grpc.CallOption) (*privatev1.ComputeInstancesGetResponse, error) {
	tenant := c.tenant
	if c.lookupTenant != nil {
		var err error
		tenant, err = c.lookupTenant(ctx, req.GetId())
		if err != nil {
			return nil, err
		}
	}
	saved := c.saved
	if c.savedByID != nil {
		saved = c.savedByID[req.GetId()]
	}
	return privatev1.ComputeInstancesGetResponse_builder{Object: privatev1.ComputeInstance_builder{
		Id:       req.GetId(),
		Metadata: privatev1.Metadata_builder{Tenant: tenant, Project: c.project, Version: 7}.Build(),
		Status:   privatev1.ComputeInstanceStatus_builder{Volumes: saved}.Build(),
	}.Build()}.Build(), nil
}

func (c *computeDiskTestInstances) Update(_ context.Context, req *privatev1.ComputeInstancesUpdateRequest, _ ...grpc.CallOption) (*privatev1.ComputeInstancesUpdateResponse, error) {
	if c.update != nil {
		if err := c.update(req); err != nil {
			return nil, err
		}
	}
	c.saved = req.GetObject().GetStatus().GetVolumes()
	if c.savedByID != nil {
		c.savedByID[req.GetObject().GetId()] = c.saved
	}
	return privatev1.ComputeInstancesUpdateResponse_builder{Object: req.GetObject()}.Build(), nil
}

var _ = Describe("ComputeInstance disk provisioning", func() {
	const (
		namespace = "default"
		tenant    = "volume-api-test-tenant"
		project   = "volume-api-test-project"
		id        = "compute-id"
		bootName  = "ci-compute-id-boot"
		dataName  = "ci-compute-id-disk-1"
	)
	var (
		instance  *v1alpha1.ComputeInstance
		volumes   *computeDiskTestVolumes
		instances *computeDiskTestInstances
		r         *ComputeInstanceReconciler
		aap       *wlFakeAAP
		req       mcreconcile.Request
	)

	BeforeEach(func() {
		createReadyTenant(ctx, namespace, tenant)
		DeferCleanup(func() { deleteTenantInNamespace(ctx, namespace, tenant) })
		spec := newTestComputeInstanceSpec("test_template")
		spec.DiskImage = &v1alpha1.ComputeInstanceDiskImageReference{
			ID: "image-id", Name: "image", Tenant: "shared", Project: "images", Shared: true,
		}
		spec.AdditionalDisks = []v1alpha1.DiskSpec{{SizeGiB: 42, StorageTier: "standard"}}
		instance = &v1alpha1.ComputeInstance{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "volume-api-test-",
				Namespace:    namespace,
				Labels:       map[string]string{osacComputeInstanceIDLabel: id},
				Annotations:  map[string]string{osacTenantKey: tenant},
			},
			Spec: spec,
		}
		Expect(k8sClient.Create(ctx, instance)).To(Succeed())
		key := client.ObjectKeyFromObject(instance)
		DeferCleanup(func() {
			current := &v1alpha1.ComputeInstance{}
			if k8sClient.Get(ctx, key, current) == nil {
				current.Finalizers = nil
				Expect(k8sClient.Update(ctx, current)).To(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, current))).To(Succeed())
			}
		})
		volumes = &computeDiskTestVolumes{records: map[string]*privatev1.Volume{}}
		volumes.list = func(req *privatev1.VolumesListRequest) []*privatev1.Volume {
			Expect(req.GetFilter()).To(ContainSubstring(fmt.Sprintf("this.spec.compute_instance.id == %q", id)))
			Expect(req.GetFilter()).To(ContainSubstring(fmt.Sprintf("this.metadata.tenant == %q", tenant)))
			for _, name := range []string{bootName, dataName} {
				if strings.Contains(req.GetFilter(), fmt.Sprintf("this.metadata.name == %q", name)) && volumes.records[name] != nil {
					return []*privatev1.Volume{volumes.records[name]}
				}
			}
			return nil
		}
		instances = &computeDiskTestInstances{tenant: tenant, project: project}
		r, aap = newTestCIReconcilerWithAAP(false, namespace, namespace, namespace, time.Second)
		r.Client = k8sClient
		r.APIReader = k8sClient
		r.VolumesClient = volumes
		r.ComputeInstancesClient = instances
		req = mcreconcile.Request{Request: reconcile.Request{NamespacedName: key}}
	})

	It("projects created disk IDs and launches AAP in the same pass with their returned names", func() {
		instances.update = func(req *privatev1.ComputeInstancesUpdateRequest) error {
			Expect(req.GetLock()).To(BeTrue())
			Expect(req.GetObject().GetMetadata().GetVersion()).To(BeNumerically("==", 7))
			Expect(req.GetUpdateMask().GetPaths()).To(Equal([]string{"status.volumes"}))
			return nil
		}
		volumes.create = func(volume *privatev1.Volume) error {
			volume.GetMetadata().SetName("returned-" + volume.GetMetadata().GetName())
			return nil
		}
		aap.onLaunch = func(_ wlLaunch) {
			Expect(instances.saved).To(HaveLen(2))
		}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(aap.tasks()).To(Equal([]string{computeInstanceProvisionTask}))
		Expect(aap.lastVars()["vm_disk_volume_names"]).To(Equal(map[string]any{
			"boot":   "returned-" + bootName,
			"disk-1": "returned-" + dataName,
		}))
		boot := volumes.records[bootName]
		Expect(boot.GetSpec().GetComputeInstance().GetId()).To(Equal(id))
		Expect(boot.GetMetadata().GetTenant()).To(Equal(tenant))
		Expect(boot.GetMetadata().GetProject()).To(Equal(project))
		Expect(boot.GetSpec().GetDiskImage().GetId()).To(Equal("image-id"))
		Expect(boot.GetSpec().GetDiskImage().GetName()).To(Equal("image"))
		Expect(boot.GetSpec().GetDiskImage().GetTenant()).To(Equal("shared"))
		Expect(boot.GetSpec().GetDiskImage().GetProject()).To(Equal("images"))
		Expect(boot.GetSpec().GetDiskImage().GetShared()).To(BeTrue())
		Expect(boot.GetSpec().HasTopology()).To(BeFalse())
		Expect(volumes.records[dataName].GetSpec().HasDiskImage()).To(BeFalse())
	})

	It("adopts the original disk after a committed response is lost", func() {
		volumes.create = func(volume *privatev1.Volume) error {
			if volume.GetSpec().GetDiskKey() == "boot" {
				volume.GetSpec().GetDiskImage().SetName("canonical-image")
				volumes.records[bootName] = volume
				return status.Error(codes.Unavailable, "lost response")
			}
			return nil
		}
		_, err := r.Reconcile(ctx, req)
		Expect(status.Code(err)).To(Equal(codes.Unavailable))
		Expect(aap.tasks()).To(BeEmpty())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(volumes.records).To(HaveLen(2))
		Expect(instances.saved).To(HaveLen(2))
		Expect(instances.saved[0].GetVolumeId()).To(Equal("id-" + bootName))
		Expect(aap.tasks()).To(Equal([]string{computeInstanceProvisionTask}))
	})

	It("reports the conflicting field without launching AAP", func() {
		volumes.create = func(volume *privatev1.Volume) error {
			volume.GetSpec().SetSizeGib(500)
			volumes.records[bootName] = volume
			return status.Error(codes.AlreadyExists, "duplicate Volume name")
		}
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, instance)).To(Succeed())
		Expect(instance.Status.Phase).To(Equal(v1alpha1.ComputeInstancePhaseFailed))
		Expect(instance.GetStatusCondition(v1alpha1.ComputeInstanceConditionProvisioned).Message).To(ContainSubstring("size_gib"))
		Expect(aap.tasks()).To(BeEmpty())
		Expect(instances.saved).To(BeEmpty())
	})
})
