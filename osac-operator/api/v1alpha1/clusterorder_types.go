/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

// Important: Run "make" to regenerate code after modifying this file

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// UpgradeAttemptIDAnnotation identifies the current cluster upgrade attempt on
	// a ClusterOrder and the attempt stamped on a HyperShift resource.
	UpgradeAttemptIDAnnotation = "osac.openshift.io/upgrade-attempt-id"
)

// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// ClusterOrderSpec defines the desired state of ClusterOrder
// +kubebuilder:validation:XValidation:rule="has(self.addOnOperators) == has(oldSelf.addOnOperators) && (!has(self.addOnOperators) || self.addOnOperators == oldSelf.addOnOperators)",message="addOnOperators is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.networkAttachment) == has(oldSelf.networkAttachment) && (!has(self.networkAttachment) || self.networkAttachment == oldSelf.networkAttachment)",message="networkAttachment is immutable after creation"
// +kubebuilder:validation:XValidation:rule="has(self.sshKey) == has(oldSelf.sshKey) && (!has(self.sshKey) || self.sshKey == oldSelf.sshKey)",message="sshKey is immutable after creation"
// +kubebuilder:validation:XValidation:rule="(!has(oldSelf.supportsAutomaticCaaSEndpoints) && has(self.supportsAutomaticCaaSEndpoints) && self.supportsAutomaticCaaSEndpoints) || (has(self.supportsAutomaticCaaSEndpoints) == has(oldSelf.supportsAutomaticCaaSEndpoints) && (!has(self.supportsAutomaticCaaSEndpoints) || self.supportsAutomaticCaaSEndpoints == oldSelf.supportsAutomaticCaaSEndpoints))",message="supportsAutomaticCaaSEndpoints is immutable except for migration from unset to true"
// +kubebuilder:validation:XValidation:rule="has(self.ingressAllocatedAddress) == has(oldSelf.ingressAllocatedAddress) && (!has(self.ingressAllocatedAddress) || self.ingressAllocatedAddress == oldSelf.ingressAllocatedAddress)",message="ingressAllocatedAddress is immutable after creation"
type ClusterOrderSpec struct {
	// TemplateID is the unique identigier of the cluster template to use when creating this cluster
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Pattern=^[a-zA-Z_][a-zA-Z0-9._]*$
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="templateID is immutable"
	TemplateID string `json:"templateID,omitempty"`
	// SupportsAutomaticCaaSEndpoints is copied from the resolved ClusterTemplate
	// capability and selects the automatic CaaS endpoint lifecycle.
	// +kubebuilder:validation:Optional
	SupportsAutomaticCaaSEndpoints bool `json:"supportsAutomaticCaaSEndpoints,omitempty"`
	// TemplateParameters is a JSON-encoded map of the parameter values for the
	// selected cluster template.
	// +kubebuilder:validation:Optional
	TemplateParameters string `json:"templateParameters,omitempty"`
	// NodeRequests defines the types of nodes and number of each type of node that will be used
	// to build the cluster. Each request selects a bare-metal or virtual-machine instance type.
	// +kubebuilder:validation:Optional
	NodeRequests []NodeRequest `json:"nodeRequests,omitempty"`
	// AddOnOperators lists the stable names of operators requested for the cluster.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:Pattern=`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`
	AddOnOperators []string `json:"addOnOperators,omitempty"`

	// PullSecret contains credentials for authenticating to container image repositories.
	// If not provided, the provider's default pull secret is used.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=262144
	PullSecret string `json:"pullSecret,omitempty"`
	// SSHKey references the fulfillment Secret holding the cluster's registered
	// SSH public key. Only the canonical Secret ID is stored here; key material
	// is resolved by the operator when launching provisioning jobs and creating
	// bare-metal worker instances.
	// +kubebuilder:validation:Optional
	SSHKey *FulfillmentSecretReference `json:"sshKey,omitempty"`
	// ReleaseImage is the OCP release image URL that controls the OpenShift version.
	// If not provided, the template's default release image is used.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*|\[[A-Fa-f0-9:]+\])(?::[0-9]+)?(?:/[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*)+(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}(?:@sha256:[A-Fa-f0-9]{64})?|@sha256:[A-Fa-f0-9]{64})$`
	ReleaseImage string `json:"releaseImage,omitempty"`
	// Network contains cluster networking configuration.
	// +kubebuilder:validation:Optional
	Network *ClusterNetworkSpec `json:"network,omitempty"`

	// NetworkAttachment connects this cluster to a tenant subnet.
	// All node sets share the same subnet; the fabric interface for each
	// node set is resolved from the selected BareMetalInstanceType.
	// When omitted, the system populates the field from the tenant's
	// default subnet and security groups during creation.
	// +kubebuilder:validation:Optional
	NetworkAttachment *ClusterNetworkAttachment `json:"networkAttachment,omitempty"`
	// IngressAllocatedAddress is the Fulfillment-assigned guest MetalLB address.
	// The ClusterOrder controller validates it against the Subnet's recorded
	// load-balancer VIP range and never allocates or releases it.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Format=ipv4
	IngressAllocatedAddress string `json:"ingressAllocatedAddress,omitempty"`
}

// ClusterNetworkSpec defines networking configuration for a cluster.
type ClusterNetworkSpec struct {
	// PodCIDR is the CIDR for the cluster's pod network.
	// Defaults to 10.128.0.0/14 if not specified.
	// +kubebuilder:validation:Optional
	// Coarse format check only — full CIDR validation (e.g. net.ParseCIDR) is done server-side.
	// +kubebuilder:validation:Pattern=`^([0-9]{1,3}\.){3}[0-9]{1,3}/[0-9]{1,2}$`
	PodCIDR string `json:"podCIDR,omitempty"`
	// ServiceCIDR is the CIDR for the cluster's service network.
	// Defaults to 172.30.0.0/16 if not specified.
	// +kubebuilder:validation:Optional
	// Coarse format check only — full CIDR validation (e.g. net.ParseCIDR) is done server-side.
	// +kubebuilder:validation:Pattern=`^([0-9]{1,3}\.){3}[0-9]{1,3}/[0-9]{1,2}$`
	ServiceCIDR string `json:"serviceCIDR,omitempty"`
}

// ClusterNetworkAttachment defines the network attachment for a cluster,
// connecting it to a tenant subnet with optional security groups.
type ClusterNetworkAttachment struct {
	// SubnetRef is the Fulfillment API ID of the Subnet CR that the cluster connects to.
	// The subnet must be in Ready state at creation time.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	SubnetRef string `json:"subnetRef"`

	// SecurityGroupRefs lists Fulfillment API IDs of SecurityGroups to apply to the cluster's
	// network attachment. All security groups must belong to the same virtual
	// network as the subnet.
	// +kubebuilder:validation:Optional
	SecurityGroupRefs []string `json:"securityGroupRefs,omitempty"`
}

// +kubebuilder:validation:XValidation:rule="has(self.bareMetal) != has(self.virtualMachine)",message="exactly one of bareMetal or virtualMachine is required"
type NodeRequest struct {
	// NodeSet is the logical group key from the Fulfillment Cluster's spec.node_sets.
	// It is independent of the selected instance type.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	NodeSet string `json:"nodeSet"`
	// NumberOfNodes describes the desired number of nodes of this instance type.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	NumberOfNodes int `json:"numberOfNodes"`
	// BareMetal holds bare-metal-specific configuration for this node set.
	// +kubebuilder:validation:Optional
	BareMetal *BareMetalNodeSpec `json:"bareMetal,omitempty"`
	// VirtualMachine holds virtual-machine-specific configuration for this node set.
	// +kubebuilder:validation:Optional
	VirtualMachine *VirtualMachineNodeSpec `json:"virtualMachine,omitempty"`
	// ReleaseImage is the desired OpenShift release image for this node set.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*|\[[A-Fa-f0-9:]+\])(?::[0-9]+)?(?:/[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*)+(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}(?:@sha256:[A-Fa-f0-9]{64})?|@sha256:[A-Fa-f0-9]{64})$`
	ReleaseImage string `json:"releaseImage,omitempty"`
}

// NodeRequestStatus records the observed node count and version for a node set.
// An existing entry retains its last positive count while the NodePool has zero
// observed replicas (e.g. during node drain). Its version is refreshed from the
// selected NodePool's nonempty status.version independently of the replica count.
// +kubebuilder:validation:XValidation:rule="has(self.bareMetal) != has(self.virtualMachine)",message="exactly one of bareMetal or virtualMachine is required"
type NodeRequestStatus struct {
	// NodeSet identifies the logical group whose observed count is reported.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	NodeSet string `json:"nodeSet"`
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=0
	NumberOfNodes int `json:"numberOfNodes"`
	// +kubebuilder:validation:Optional
	BareMetal *BareMetalNodeSpec `json:"bareMetal,omitempty"`
	// +kubebuilder:validation:Optional
	VirtualMachine *VirtualMachineNodeSpec `json:"virtualMachine,omitempty"`
	// ObservedVersion is the OpenShift version reported by this node set's
	// selected NodePool, independently of an OSAC upgrade attempt.
	// +kubebuilder:validation:Optional
	ObservedVersion string `json:"observedVersion,omitempty"`
	// AppliedRelease identifies the payload observed for the current NodePool revision.
	// +kubebuilder:validation:Optional
	AppliedRelease *NodePoolReleaseObservation `json:"appliedRelease,omitempty"`
	// UpgradeObservation reports this node set's observed version and state in
	// the current whole-cluster upgrade attempt.
	// +kubebuilder:validation:Optional
	UpgradeObservation *UpgradeObservation `json:"upgradeObservation,omitempty"`
}

// NodePoolReleaseObservation ties the applied payload to one observed NodePool revision.
type NodePoolReleaseObservation struct {
	NodePoolUID     string `json:"nodePoolUID"`
	ResourceVersion string `json:"resourceVersion"`
	Digest          string `json:"digest"`
}

// DigestFor returns the applied payload digest for the exact observed object.
func (o *NodePoolReleaseObservation) DigestFor(pool metav1.Object) string {
	if o == nil || o.NodePoolUID == "" || o.ResourceVersion == "" ||
		o.NodePoolUID != string(pool.GetUID()) || o.ResourceVersion != pool.GetResourceVersion() {
		return ""
	}
	return o.Digest
}

// UpgradeObservation carries one component's observed version and state from
// HyperShift to Fulfillment feedback during a whole-cluster upgrade attempt.
type UpgradeObservation struct {
	// AttemptID links this observation to the current whole-cluster attempt.
	// +kubebuilder:validation:Required
	AttemptID string `json:"attemptID"`
	// Version is the OpenShift version observed on the selected control plane or
	// node pool.
	Version string `json:"version,omitempty"`
	// ReadyAtVersion reports that a NodePool is ready at Version; it is unused for
	// control-plane observations. Feedback compares Version with the private
	// attempt target.
	ReadyAtVersion bool `json:"readyAtVersion,omitempty"`
	// State reports observed progress or a terminal result for the selected
	// component.
	// +kubebuilder:validation:Enum=Progressing;Succeeded
	State UpgradeObservationState `json:"state,omitempty"`
}

type UpgradeObservationState string

const (
	UpgradeObservationProgressing UpgradeObservationState = "Progressing"
	UpgradeObservationSucceeded   UpgradeObservationState = "Succeeded"
)

// BareMetalNodeSpec holds configuration specific to bare-metal node requests.
type BareMetalNodeSpec struct {
	// InstanceType names the BareMetalInstanceType (hardware profile) for the
	// nodes in this request.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	InstanceType string `json:"instanceType"`
	// FabricInterface is the host NIC name used for tenant network traffic.
	// When set, IP discovery filters Agent inventory interfaces by this name,
	// preventing the provisioning NIC address from being returned.
	// Resolved from the instance type's fabric network port; may also be set explicitly.
	// +kubebuilder:validation:Optional
	FabricInterface string `json:"fabricInterface,omitempty"`
}

// VirtualMachineNodeSpec holds configuration specific to virtual-machine node requests.
type VirtualMachineNodeSpec struct {
	// InstanceType names the Fulfillment InstanceType for the nodes in this request.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	InstanceType string `json:"instanceType"`
}

// IsBareMetal reports whether this node request targets bare-metal workers.
func (nr NodeRequest) IsBareMetal() bool {
	return nr.BareMetal != nil
}

// HasBareMetalNodeSet reports whether the ClusterOrder requests any bare-metal node set.
func (co *ClusterOrder) HasBareMetalNodeSet() bool {
	for i := range co.Spec.NodeRequests {
		if co.Spec.NodeRequests[i].IsBareMetal() {
			return true
		}
	}
	return false
}

// IsVirtualMachine reports whether this node request targets virtual-machine workers.
func (nr NodeRequest) IsVirtualMachine() bool {
	return nr.VirtualMachine != nil
}

// HasVirtualMachineNodeSet reports whether the ClusterOrder requests any virtual-machine node set.
func (co *ClusterOrder) HasVirtualMachineNodeSet() bool {
	for i := range co.Spec.NodeRequests {
		if co.Spec.NodeRequests[i].IsVirtualMachine() {
			return true
		}
	}
	return false
}

// ClusterOrderPhaseType is a valid value for .status.phase
type ClusterOrderPhaseType string

const (
	// ClusterOrderPhaseProgressing means an update is in progress
	ClusterOrderPhaseProgressing ClusterOrderPhaseType = "Progressing"

	// ClusterOrderPhaseFailed means the cluster deployment or update has failed
	ClusterOrderPhaseFailed ClusterOrderPhaseType = "Failed"

	// ClusterOrderPhaseReady means the cluster and all associated resources are ready
	ClusterOrderPhaseReady ClusterOrderPhaseType = "Ready"

	// ClusterOrderPhaseDeleting means there has been a request to delete the ClusterOrder
	ClusterOrderPhaseDeleting ClusterOrderPhaseType = "Deleting"
)

// ClusterOrderConditionType is a valid value for .status.conditions.type
type ClusterOrderConditionType string

const (
	// ClusterOrderConditionAccepted means the order has been accepted but work has not yet started
	ClusterOrderConditionAccepted ClusterOrderConditionType = "Accepted"

	// ClusterOrderConditionProgressing means that an update is in progress
	ClusterOrderConditionProgressing ClusterOrderConditionType = "Progressing"

	// ClusterOrderConditionControlPlaneAvailable means the cluster control plane is ready
	ClusterOrderConditionControlPlaneAvailable ClusterOrderConditionType = "ControlPlaneAvailable"

	// ClusterOrderConditionAvailable means the cluster is available
	ClusterOrderConditionAvailable ClusterOrderConditionType = "Available"

	// ClusterOrderConditionClusterStorageReady indicates whether StorageClasses
	// and CSI drivers are installed on the CaaS cluster for this tenant.
	// Owned by the OSAC Storage Controller. Does not gate Phase=Ready.
	ClusterOrderConditionClusterStorageReady ClusterOrderConditionType = "ClusterStorageReady"

	// ClusterOrderConditionAddOnOperatorsReady indicates whether all add-on
	// operators have been successfully installed on the provisioned cluster.
	// Owned by the AddOnOperatorReconciler. Does not gate Phase=Ready.
	ClusterOrderConditionAddOnOperatorsReady ClusterOrderConditionType = "AddOnOperatorsReady"

	// ClusterOrderConditionCSIDriverReady indicates whether the OSAC CSI
	// driver install job has completed for the cluster. Owned by the
	// CSIInstallReconciler. Does not gate Phase=Ready.
	ClusterOrderConditionCSIDriverReady ClusterOrderConditionType = "CSIDriverReady"
	// ClusterOrderConditionFulfillmentTrustReady indicates whether fulfillment trust is synchronized.
	ClusterOrderConditionFulfillmentTrustReady ClusterOrderConditionType = "FulfillmentTrustReady"
	// ClusterOrderConditionManagementPublicationReady indicates the management API endpoint is ready.
	ClusterOrderConditionManagementPublicationReady ClusterOrderConditionType = "ManagementPublicationReady"
	// ClusterOrderConditionEndpointsReady indicates the requested external endpoints and DNS are ready.
	ClusterOrderConditionEndpointsReady ClusterOrderConditionType = "EndpointsReady"
	// ClusterOrderConditionClusterTeardownReady gates worker and core cleanup until
	// endpoint resources and cancelled endpoint jobs are gone.
	ClusterOrderConditionClusterTeardownReady ClusterOrderConditionType = "ClusterTeardownReady"
	// ClusterOrderConditionWorkerSecurityGroupsUnfiltered reports that the
	// provider does not filter worker-port SecurityGroups, so physical worker
	// traffic is unfiltered. It is informational and does not gate readiness.
	ClusterOrderConditionWorkerSecurityGroupsUnfiltered ClusterOrderConditionType = "WorkerSecurityGroupsUnfiltered"
)

// Reasons of the CSIDriverReady ClusterOrder condition.
const (
	// ClusterOrderReasonCSIDriverInstalling means no CSI install job has
	// finished yet, or one is running.
	ClusterOrderReasonCSIDriverInstalling = "CSIDriverInstalling"
	// ClusterOrderReasonCSIDriverInstalled means the latest CSI install job
	// succeeded.
	ClusterOrderReasonCSIDriverInstalled = "CSIDriverInstalled"
	// ClusterOrderReasonCSIDriverInstallFailed means the latest CSI install
	// job failed or could not be launched. It is retried with backoff.
	ClusterOrderReasonCSIDriverInstallFailed = "CSIDriverInstallFailed"
)

// ClusterOrderClusterReferenceType contains a reference to the namespace created by this ClusterOrder
type ClusterOrderClusterReferenceType struct {
	// Namespace that contains the HostedCluster resource
	Namespace          string `json:"namespace"`
	HostedClusterName  string `json:"hostedClusterName"`
	ServiceAccountName string `json:"serviceAccountName"`
	RoleBindingName    string `json:"roleBindingName"`
}

// AddOnOperatorJobStatus tracks one add-on operator installation attempt.
// Name is the stable Ansible role name for the operator.
type AddOnOperatorJobStatus struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	JobStatus `json:",inline"`
}

// ClusterOrderStatus defines the observed state of ClusterOrder
type ClusterOrderStatus struct {
	// ObservedVersion is the latest completed OpenShift version reported by the
	// selected HostedCluster. It is independent of an OSAC upgrade attempt.
	// +kubebuilder:validation:Optional
	ObservedVersion string `json:"observedVersion,omitempty"`
	// UpgradeObservation reports the control-plane component's observed version
	// and state in the current whole-cluster upgrade attempt.
	// +kubebuilder:validation:Optional
	UpgradeObservation *UpgradeObservation `json:"upgradeObservation,omitempty"`
	// Phase provides a single-value overview of the state of the ClusterOrder
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Enum=Progressing;Failed;Ready;Deleting
	Phase ClusterOrderPhaseType `json:"phase,omitempty"`

	// PhaseTransitionTime records when the controller last changed Phase. It moves only
	// when Phase changes, so metering can bill state changes from the moment they happened
	// rather than from when feedback noticed them: during a fulfillment outage every
	// transition would otherwise be dated at recovery. It follows the RunningConfigSince
	// pattern: stamped once per phase change, kept when unchanged.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Format=date-time
	PhaseTransitionTime *metav1.Time `json:"phaseTransitionTime,omitempty"`

	// Conditions holds an array of metav1.Condition that describe the state of the ClusterOrder
	// +kubebuilder:validation:Optional
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`

	// Reference to the namespace that contains the HostedCluster resource
	// +kubebuilder:validation:Optional
	ClusterReference *ClusterOrderClusterReferenceType `json:"clusterReference,omitempty"`

	// NodeRequests reflects how many nodes are currently associated with the ClusterOrder
	NodeRequests []NodeRequestStatus `json:"nodeRequests,omitempty"`

	// ProvisioningJobs tracks the history of provision and deprovision operations
	// Ordered chronologically, with latest operations at the end
	// Limited to the last N jobs (configurable via OSAC_MAX_JOB_HISTORY, default 10)
	// +kubebuilder:validation:Optional
	ProvisioningJobs []JobStatus `json:"provisioningJobs,omitempty"`
	// ClusterStorageJobs holds the history of cluster storage provisioning/deprovisioning jobs
	// +kubebuilder:validation:Optional
	ClusterStorageJobs []JobStatus `json:"clusterStorageJobs,omitempty"`

	// AddOnOperatorJobs holds the per-operator installation job history.
	// One entry is recorded for each operator attempt.
	// +kubebuilder:validation:Optional
	AddOnOperatorJobs []AddOnOperatorJobStatus `json:"addOnOperatorJobs,omitempty"`

	// CSIInstallJobs holds the history of the jobs that install the OSAC CSI
	// driver for this cluster.
	// +kubebuilder:validation:Optional
	CSIInstallJobs []JobStatus `json:"csiInstallJobs,omitempty"`
	// FulfillmentTrustBundleHash is the hash of the last synchronized fulfillment trust bundle.
	// +kubebuilder:validation:Optional
	FulfillmentTrustBundleHash string `json:"fulfillmentTrustBundleHash,omitempty"`

	// DesiredConfigVersion identifies the spec and upgrade attempt for provisioning.
	// +kubebuilder:validation:Optional
	DesiredConfigVersion string `json:"desiredConfigVersion,omitempty"`

	// ApiEndpoint is the management API VIP reported by the HostedControlPlane Service.
	// +kubebuilder:validation:Optional
	ApiEndpoint string `json:"apiEndpoint,omitempty"`

	// IngressEndpoint is the guest ingress Service address reported by the cluster.
	// +kubebuilder:validation:Optional
	IngressEndpoint string `json:"ingressEndpoint,omitempty"`

	// APIURL is the public API URL after the API ExternalIP and DNS record are ready.
	// +kubebuilder:validation:Optional
	APIURL string `json:"apiURL,omitempty"`

	// ConsoleURL is the public console URL after ingress is ready.
	// +kubebuilder:validation:Optional
	ConsoleURL string `json:"consoleURL,omitempty"`

	// APIDNSRecordsPublishedTime records when the API DNS records were last published.
	// +kubebuilder:validation:Optional
	APIDNSRecordsPublishedTime *metav1.Time `json:"apiDNSRecordsPublishedTime,omitempty"`
	// APIDNS tracks the marker lifecycle for the held API attachment.
	APIDNS *ClusterEndpointDNSStatus `json:"apiDNS,omitempty"`
	// IngressDNS tracks the marker lifecycle for the held ingress attachment.
	IngressDNS *ClusterEndpointDNSStatus `json:"ingressDNS,omitempty"`
	// APIDNSHostedClusterName records the HostedCluster name used for API DNS
	// publication. It is retained until API DNS cleanup succeeds, including when
	// publication only partially completed.
	// +kubebuilder:validation:Optional
	APIDNSHostedClusterName string `json:"apiDNSHostedClusterName,omitempty"`
	// IngressDNSHostedClusterName records the HostedCluster name used for ingress
	// DNS publication. It is retained until ingress DNS cleanup succeeds, including
	// when publication only partially completed.
	// +kubebuilder:validation:Optional
	IngressDNSHostedClusterName string `json:"ingressDNSHostedClusterName,omitempty"`
	// IngressDNSBaseDomain records the base domain supplied to the bootstrap
	// ingress DNS publication. It is persisted before the first publication so
	// cleanup can remove records after the HostedCluster and endpoint URLs vanish.
	// +kubebuilder:validation:Optional
	IngressDNSBaseDomain string `json:"ingressDNSBaseDomain,omitempty"`

	// Jobs tracks ClusterOrder Fabric Manager and guest endpoint tasks.
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=task
	// +listMapKey=manager
	Jobs []NetworkJobStatus `json:"jobs,omitempty"`

	// EndpointDNSInputAddresses records, by publication task, the endpoint
	// address the running or completed job was launched with. The result of a
	// publication is valid only for that address, so a later reconcile cannot
	// attribute it to an address that changed while the job ran. The engine
	// records an adopted job's own launch input here before it persists the job
	// identity.
	// +kubebuilder:validation:Optional
	EndpointDNSInputAddresses map[string]string `json:"endpointDNSInputAddresses,omitempty"`

	// DesiredWorkers is the sum of the positive numberOfNodes values of the
	// requested bare-metal node sets. It reports the requested capacity even before
	// any reservation or backing instance exists, and is independent of the length
	// of status.workers.
	// Populated by the BareMetalWorkerReconciler.
	// +kubebuilder:validation:Optional
	DesiredWorkers *int32 `json:"desiredWorkers,omitempty"`

	// CurrentWorkers is the number of retained requested slots that hold a
	// verified BareMetalInstance identity in an active phase (Provisioning,
	// WaitingForAgent, Binding, or Ready). Identity-less reservations, Failed,
	// retiring, surplus, and non-bare-metal entries are excluded.
	// Populated by the BareMetalWorkerReconciler.
	// +kubebuilder:validation:Optional
	CurrentWorkers *int32 `json:"currentWorkers,omitempty"`

	// ReadyWorkers is the subset of CurrentWorkers in the Ready phase, limited to
	// the requested node-set membership.
	// Populated by the BareMetalWorkerReconciler.
	// +kubebuilder:validation:Optional
	ReadyWorkers *int32 `json:"readyWorkers,omitempty"`

	// Workers holds per-worker lifecycle state for CaaS-managed worker resources.
	// Populated by and owned by the BareMetalWorkerReconciler, which also owns the
	// aggregate counts above.
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=name
	Workers []WorkerStatus `json:"workers,omitempty"`
}

// ClusterEndpointDNSStatus is the durable DNS checkpoint for one automatic
// endpoint. Ingress bootstrap pins the ExternalIP before an attachment exists.
type ClusterEndpointDNSStatus struct {
	OrderUID          string `json:"orderUID"`
	Kind              string `json:"kind"`
	HostedClusterName string `json:"hostedClusterName"`
	BaseDomain        string `json:"baseDomain"`
	AttachmentName    string `json:"attachmentName,omitempty"`
	AttachmentNS      string `json:"attachmentNamespace,omitempty"`
	AttachmentUID     string `json:"attachmentUID,omitempty"`
	ExternalIPRef     string `json:"externalIPRef"`
	ExternalIPName    string `json:"externalIPName"`
	ExternalIPNS      string `json:"externalIPNamespace"`
	ExternalIPUID     string `json:"externalIPUID"`
	Address           string `json:"address"`
	// +kubebuilder:validation:Minimum=1
	Generation int64 `json:"generation"`
	// +kubebuilder:validation:Minimum=1
	Predecessor int64 `json:"predecessor,omitempty"`
	// +kubebuilder:validation:Enum=Reserved;Active;Published;Deleting;CleanupVerified;FirstInitRejected;Released
	Phase              string `json:"phase"`
	Operation          string `json:"operation,omitempty"`
	AttemptID          string `json:"attemptID,omitempty"`
	PriorInitUncertain bool   `json:"priorInitUncertain,omitempty"`
	// FirstInitAttemptID identifies the first initialization independently of
	// any later revoke attempt.
	FirstInitAttemptID string `json:"firstInitAttemptID,omitempty"`
	// FirstInitPreWriteRejected retains matching evidence for diagnosis. It
	// does not authorize releasing a hold after revocation starts.
	FirstInitPreWriteRejected bool `json:"firstInitPreWriteRejected,omitempty"`
	// ActivationConfirmed records that this order established the active
	// generation. Cleanup alone cannot establish predecessor ownership.
	ActivationConfirmed bool `json:"activationConfirmed,omitempty"`
	// VerifiedRevocation distinguishes release after cleanup from release after
	// first-init rejection, which does not establish a revoked predecessor.
	VerifiedRevocation bool `json:"verifiedRevocation,omitempty"`
}

// WorkerInstanceReference identifies the Fulfillment instance for a worker.
type WorkerInstanceReference struct {
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name,omitempty"`
	// +kubebuilder:validation:Optional
	ID string `json:"id,omitempty"`
}

// WorkerAgentReference is the exact Assisted Agent incarnation correlated to a worker.
// The UID is persisted before any binding side effect and is required for later recovery.
type WorkerAgentReference struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	UID string `json:"uid"`
}

// FulfillmentSecretReference identifies a Secret stored by the fulfillment
// service. Only the canonical Secret ID is carried; key material is resolved
// through the fulfillment API at the point of use.
type FulfillmentSecretReference struct {
	// ID is the canonical fulfillment Secret identifier.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	ID string `json:"id"`
}

// WorkerKind identifies the kind of Fulfillment instance for a worker.
// +kubebuilder:validation:Enum=BareMetalInstance;ComputeInstance
type WorkerKind string

const (
	WorkerKindBareMetalInstance WorkerKind = "BareMetalInstance"
	WorkerKindComputeInstance   WorkerKind = "ComputeInstance"
)

// WorkerCreateState describes creation before the instance ID is known.
// +kubebuilder:validation:Enum=Reserved;Attempted
type WorkerCreateState string

const (
	WorkerCreateStateReserved  WorkerCreateState = "Reserved"
	WorkerCreateStateAttempted WorkerCreateState = "Attempted"
)

// WorkerStatus holds the lifecycle state of a single CaaS-managed worker resource.
type WorkerStatus struct {
	// NodeSet is the Fulfillment spec.node_sets map key identifying this worker's
	// logical group (e.g. "compute", "gpu"), not its hardware-profile name.
	// +kubebuilder:validation:Required
	NodeSet string `json:"nodeSet"`

	// InstanceType is the instance type used for this worker.
	// +kubebuilder:validation:Optional
	InstanceType string `json:"instanceType,omitempty"`

	// Name is the stable worker slot identity, unique within the cluster.
	// New slots use opaque generated names, independent of the ClusterOrder name.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Kind of Fulfillment instance for this worker.
	// +kubebuilder:validation:Required
	Kind WorkerKind `json:"kind"`

	// Name and ID of the Fulfillment instance for this worker.
	// +kubebuilder:validation:Required
	Instance WorkerInstanceReference `json:"instance"`

	// Creation state before the worker's instance ID is known.
	// Reserved means the instance name is reserved for creation.
	// Attempted means creation may have been requested, but the result is unknown.
	// An omitted value means the creation state is unknown.
	// +kubebuilder:validation:Optional
	CreateState WorkerCreateState `json:"createState,omitempty"`

	// Phase of the worker lifecycle.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=Provisioning;WaitingForAgent;Binding;Ready;Failed;Unbinding;Deleting
	Phase string `json:"phase"`

	// Agent identifies the Assisted Installer Agent for this worker.
	// +kubebuilder:validation:Optional
	Agent *WorkerAgentReference `json:"agent,omitempty"`

	// CreationTimestamp is when this worker entry was first created.
	// +kubebuilder:validation:Required
	CreationTimestamp metav1.Time `json:"creationTimestamp"`

	// AttemptCount is the monotonic identity of this worker slot's provisioning
	// incarnation. It is used in names for attempt-scoped resources and must not
	// be reset after a healthy interval.
	AttemptCount int32 `json:"attemptCount"`
	// RetryCount tracks resettable failure/backoff history. Unlike AttemptCount,
	// it may be cleared after a sustained healthy interval.
	// +kubebuilder:validation:Optional
	RetryCount int32 `json:"retryCount,omitempty"`

	// AttemptStartedAt is the durable start of the current provisioning attempt.
	// It is recorded before the first instance Create and survives lost acknowledgements.
	// AgentRegistrationTimeout uses RegistrationDeadline instead, because its clock
	// starts only after the networking prerequisites have been observed. It bounds
	// the prerequisites that never became observable.
	// +kubebuilder:validation:Optional
	AttemptStartedAt *metav1.Time `json:"attemptStartedAt,omitempty"`

	// RegistrationDeadline is the persisted Agent registration deadline derived
	// from network handoff, management publication, and API DNS publication. A
	// stored deadline is authoritative and monotonic; it expires the host only
	// when no Agent was observed for this worker.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Format=date-time
	RegistrationDeadline *metav1.Time `json:"registrationDeadline,omitempty"`

	// StallReason records why this waiting worker exceeded its registration bound
	// without being replaced (for example BindingPrerequisiteUnmet:NetworkProofPending
	// or PrerequisitesNotObservable). It is empty unless the worker is stalled,
	// and the phase stays WaitingForAgent so the reserved host is retained.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxLength=128
	StallReason string `json:"stallReason,omitempty"`

	// StalledSince is when StallReason was first recorded for the current attempt.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Format=date-time
	StalledSince *metav1.Time `json:"stalledSince,omitempty"`

	// LastFailureReason is a machine-readable reason for the last failure
	// (e.g. AgentRegistrationTimeout).
	// +kubebuilder:validation:Optional
	LastFailureReason string `json:"lastFailureReason,omitempty"`

	// LastFailureMessage is a human-readable description of the last failure.
	// +kubebuilder:validation:Optional
	LastFailureMessage string `json:"lastFailureMessage,omitempty"`

	// LastFailureTime is when the last failure occurred.
	// +kubebuilder:validation:Optional
	LastFailureTime *metav1.Time `json:"lastFailureTime,omitempty"`

	// NextRetryTime is when the controller will attempt the next retry.
	// +kubebuilder:validation:Optional
	NextRetryTime *metav1.Time `json:"nextRetryTime,omitempty"`

	// ReadySince is when the worker first transitioned to Ready after the most recent retry.
	// Used to determine when RetryCount can be reset after MinHealthyDuration.
	// +kubebuilder:validation:Optional
	ReadySince *metav1.Time `json:"readySince,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="has(self.spec) == has(oldSelf.spec)",message="spec presence is immutable after creation"
// +kubebuilder:resource:shortName=cord
// +kubebuilder:printcolumn:name="Template",type=string,JSONPath=`.spec.templateID`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Cluster Storage",type=string,JSONPath=`.status.conditions[?(@.type=="ClusterStorageReady")].status`,priority=1

// ClusterOrder is the Schema for the clusterorders API
type ClusterOrder struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ClusterOrderSpec   `json:"spec,omitempty"`
	Status ClusterOrderStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ClusterOrderList contains a list of ClusterOrder
type ClusterOrderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ClusterOrder `json:"items"`
}

// GetName returns the name of the ClusterOrder resource
func (co *ClusterOrder) GetName() string {
	return co.ObjectMeta.Name
}
