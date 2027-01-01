package driver

import (
	"context"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	klog "k8s.io/klog/v2"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	csi "github.com/container-storage-interface/spec/lib/go/csi"
)

// CreateVolume parameters carrying the PVC coordinates. The csi-provisioner
// sidecar injects them because it runs with --extra-create-metadata; they are
// the driver's only way to locate the PVC whose annotations carry the owning
// ComputeInstance.
const (
	pvcNameParam      = "csi.storage.k8s.io/pvc/name"
	pvcNamespaceParam = "csi.storage.k8s.io/pvc/namespace"

	// projectAnnotation holds the fulfillment project name. The AAP VM
	// workflow stamps it on the DataVolume and CDI copies it onto the PVC.
	// An absent annotation is valid: it means the tenant default project,
	// which fulfillment represents as the empty string.
	projectAnnotation = "osac.openshift.io/project"

	// computeInstanceIDAnnotation holds the id of the fulfillment
	// ComputeInstance that owns the disk. The AAP VM workflow stamps it on
	// the DataVolume and CDI copies it onto the PVC. Every PVC created
	// against the VMaaS StorageClasses is a VM disk, so on a VMaaS target
	// the annotation is mandatory: its absence means the annotation chain
	// broke and the volume must not be created without its owner.
	computeInstanceIDAnnotation = "osac.openshift.io/compute-instance-id"
)

// pvcAnnotations reads the annotations of the PersistentVolumeClaim a volume
// is created for.
type pvcAnnotations func(ctx context.Context, namespace, name string) (map[string]string, error)

// newInClusterPVCAnnotations reads PVC annotations from the cluster the
// driver pod runs on. VM disk PVCs are always local to the driver: on the
// hub for single-node deployments, on the workload cluster for remote
// targets. The client is constructed lazily on first use, so controllers
// that never resolve VM disk scope — the cluster-scoped CaaS deployments —
// never touch Kubernetes at all.
func newInClusterPVCAnnotations() pvcAnnotations {
	var once sync.Once
	var client *kubernetes.Clientset
	var initErr error
	return func(ctx context.Context, namespace, name string) (map[string]string, error) {
		once.Do(func() {
			cfg, err := rest.InClusterConfig()
			if err != nil {
				initErr = err
				return
			}
			client, initErr = kubernetes.NewForConfig(cfg)
		})
		if initErr != nil {
			return nil, initErr
		}
		pvc, err := client.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return pvc.Annotations, nil
	}
}

// resolveVMDiskScope resolves the compute instance owner and project for a
// volume a VMaaS-target controller creates, from the PVC's annotations. It
// runs only when the controller is neither cluster-owned nor tenant-pinned;
// cluster-scoped controllers keep their existing owner behavior.
func (c *ControllerServer) resolveVMDiskScope(ctx context.Context, req *csi.CreateVolumeRequest) (computeInstanceID, project string, err error) {
	name := req.GetParameters()[pvcNameParam]
	namespace := req.GetParameters()[pvcNamespaceParam]
	if name == "" || namespace == "" {
		return "", "", status.Error(codes.InvalidArgument,
			"parameters 'csi.storage.k8s.io/pvc/name' and 'csi.storage.k8s.io/pvc/namespace' "+
				"are required: the PVC annotations carry the owning ComputeInstance")
	}
	if c.readPVCAnnotations == nil {
		return "", "", status.Error(codes.FailedPrecondition,
			"PVC annotation reading is not configured on this controller")
	}
	annotations, err := c.readPVCAnnotations(ctx, namespace, name)
	if err != nil {
		klog.Errorf("Failed to read PVC %s/%s annotations: %v", namespace, name, err)
		return "", "", status.Errorf(codes.Unavailable,
			"failed to read PVC %s/%s annotations", namespace, name)
	}
	computeInstanceID = annotations[computeInstanceIDAnnotation]
	if computeInstanceID == "" {
		return "", "", status.Errorf(codes.InvalidArgument,
			"PVC %s/%s has no %q annotation: VM disk volumes require the owning ComputeInstance",
			namespace, name, computeInstanceIDAnnotation)
	}
	return computeInstanceID, annotations[projectAnnotation], nil
}
