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

package controller

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/event"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/providers/single"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/aap"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// mockStorageBackendsClient is a test double for StorageBackendsClient.
// By default List returns an empty response (total=0, no backends registered).
// Set listFunc/getFunc to override the response for specific test scenarios.
type mockStorageBackendsClient struct {
	listFunc     func(ctx context.Context, in *privatev1.StorageBackendsListRequest, opts ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error)
	getFunc      func(ctx context.Context, in *privatev1.StorageBackendsGetRequest, opts ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error)
	getCallCount int
}

func (m *mockStorageBackendsClient) List(ctx context.Context, in *privatev1.StorageBackendsListRequest, opts ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
	if m.listFunc != nil {
		return m.listFunc(ctx, in, opts...)
	}
	return &privatev1.StorageBackendsListResponse{}, nil
}

func (m *mockStorageBackendsClient) Get(ctx context.Context, in *privatev1.StorageBackendsGetRequest, opts ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
	m.getCallCount++
	return m.getFunc(ctx, in, opts...)
}

// registeredBackendsClient returns a mockStorageBackendsClient whose List response
// reports the given total number of registered backends.
func registeredBackendsClient(total int32) *mockStorageBackendsClient {
	return &mockStorageBackendsClient{
		listFunc: func(_ context.Context, _ *privatev1.StorageBackendsListRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
			resp := &privatev1.StorageBackendsListResponse{}
			resp.SetTotal(total)
			return resp, nil
		},
	}
}

func storageReconcileRequest(nn types.NamespacedName) mcreconcile.Request {
	return mcreconcile.Request{Request: reconcile.Request{NamespacedName: nn}}
}

// testRemoteCluster is a lightweight cluster.Cluster wrapper for multicluster tests.
type testRemoteCluster struct {
	cluster.Cluster
	client client.Client
}

// GetClient returns the fake client configured for the remote test cluster.
func (c *testRemoteCluster) GetClient() client.Client {
	return c.client
}

func (c *testRemoteCluster) GetAPIReader() client.Reader {
	return c.client
}

// newRemoteTestMcManager wraps the local test manager with a single-cluster
// provider named "remote" backed by remoteClient.
func newRemoteTestMcManager(remoteClient client.Client) mcmanager.Manager {
	mgr, err := mcmanager.WithMultiCluster(
		testMcManager.GetLocalManager(),
		single.New("remote", &testRemoteCluster{client: remoteClient}),
	)
	Expect(err).NotTo(HaveOccurred())
	return mgr
}

func createReadyTenantForStorage(ctx context.Context, name, namespace string) {
	tenant := &v1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
	}
	Expect(k8sClient.Create(ctx, tenant)).To(Succeed())

	Eventually(func() error {
		return k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, tenant)
	}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

	tenant.Status.Phase = v1alpha1.TenantPhaseReady
	tenant.Status.Namespace = name
	Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

	Eventually(func(g Gomega) {
		t := &v1alpha1.Tenant{}
		g.Expect(indexedClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, t)).To(Succeed())
		g.Expect(t.Status.Phase).To(Equal(v1alpha1.TenantPhaseReady))
	}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
}

func createHubSecret(ctx context.Context, tenantName, namespace string) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("lvms-tenant-config-%s", tenantName),
			Namespace: namespace,
			Labels: map[string]string{
				osacTenantKey:            tenantName,
				osacStorageProviderLabel: "lvms",
			},
		},
		StringData: map[string]string{
			"provider": "lvms",
		},
	}
	Expect(k8sClient.Create(ctx, secret)).To(Succeed())
	waitForIndexedClientObject(secret)
}

func createHubSecretForBackend(ctx context.Context, tenantName, backendID, provider, namespace string) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("%s-tenant-config-%s-%s", provider, tenantName, backendID),
			Namespace: namespace,
			Labels: map[string]string{
				osacTenantKey:             tenantName,
				osacStorageProviderLabel:  provider,
				osacStorageBackendIDLabel: backendID,
			},
		},
		StringData: map[string]string{
			"provider": provider,
		},
	}
	Expect(k8sClient.Create(ctx, secret)).To(Succeed())
	waitForIndexedClientObject(secret)
}

// createLabeledStorageClass creates a StorageClass labeled with the given
// tenant and storage tier and registers a DeferCleanup hook to delete it.
func createLabeledStorageClass(ctx context.Context, name, tenant, tier string) {
	sc := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				osacTenantKey:        tenant,
				osacStorageTierLabel: tier,
			},
		},
		Provisioner: "kubernetes.io/no-provisioner",
	}
	Expect(k8sClient.Create(ctx, sc)).To(Succeed())
	waitForIndexedClientObject(sc)
	DeferCleanup(func() {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, sc))).To(Succeed())
	})
}

// createOSACManagedStorageClass creates a tenant StorageClass carrying the
// managed-by label that OSAC teardown requires before deleting it, and
// registers a DeferCleanup hook to delete it.
func createOSACManagedStorageClass(ctx context.Context, name, tenant, tier string) {
	sc := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				osacTenantKey:                  tenant,
				osacStorageTierLabel:           tier,
				"app.kubernetes.io/managed-by": "osac-aap",
			},
		},
		Provisioner: "kubernetes.io/no-provisioner",
	}
	Expect(k8sClient.Create(ctx, sc)).To(Succeed())
	waitForIndexedClientObject(sc)
	DeferCleanup(func() {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, sc))).To(Succeed())
	})
}

// drainEvents returns and removes every event currently buffered in recorder.
func drainEvents(recorder *events.FakeRecorder) []string {
	var drained []string
	for len(recorder.Events) > 0 {
		drained = append(drained, <-recorder.Events)
	}
	return drained
}

// waitForStorageClassInCache polls the local manager's cached client until the
// named StorageClass is visible to controller reads.
func waitForStorageClassInCache(scName string) {
	Eventually(func() error {
		return testMcManager.GetLocalManager().GetClient().Get(context.Background(),
			client.ObjectKey{Name: scName}, &storagev1.StorageClass{})
	}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
}

type mockStorageTiersLister struct {
	listFunc      func(ctx context.Context, in *privatev1.StorageTiersListRequest, opts ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error)
	listCallCount int
}

func (m *mockStorageTiersLister) List(ctx context.Context, in *privatev1.StorageTiersListRequest, opts ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
	m.listCallCount++
	return m.listFunc(ctx, in, opts...)
}

// staleCSIDriverReadyClient lists ClusterOrders as a lagging cache would,
// with CSIDriverReady still False/Installing, while reads through the API
// server see the current condition.
type staleCSIDriverReadyClient struct {
	client.Client
}

func (c *staleCSIDriverReadyClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := c.Client.List(ctx, list, opts...); err != nil {
		return err
	}
	if orders, ok := list.(*v1alpha1.ClusterOrderList); ok {
		for i := range orders.Items {
			orders.Items[i].SetStatusCondition(string(v1alpha1.ClusterOrderConditionCSIDriverReady),
				metav1.ConditionFalse, "CSI install job is running",
				v1alpha1.ClusterOrderReasonCSIDriverInstalling)
		}
	}
	return nil
}

// racingCSIDriverReadyClient makes the CSI install controller win a race: on
// the first ClusterOrder status patch, it first writes CSIDriverReady=True
// straight to the API server, as that controller would after the storage
// reconciler read the ClusterOrder.
type racingCSIDriverReadyClient struct {
	client.Client
	raced bool
}

func (c *racingCSIDriverReadyClient) Status() client.SubResourceWriter {
	return &racingCSIDriverReadyStatusWriter{SubResourceWriter: c.Client.Status(), c: c}
}

type racingCSIDriverReadyStatusWriter struct {
	client.SubResourceWriter
	c *racingCSIDriverReadyClient
}

func (w *racingCSIDriverReadyStatusWriter) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	if _, ok := obj.(*v1alpha1.ClusterOrder); ok && !w.c.raced {
		w.c.raced = true
		current := &v1alpha1.ClusterOrder{}
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), current); err != nil {
			return err
		}
		current.SetStatusCondition(string(v1alpha1.ClusterOrderConditionCSIDriverReady),
			metav1.ConditionTrue, "CSI driver installed", v1alpha1.ClusterOrderReasonCSIDriverInstalled)
		if err := k8sClient.Status().Update(ctx, current); err != nil {
			return err
		}
	}
	return w.SubResourceWriter.Patch(ctx, obj, patch, opts...)
}

// mockSecretsClient is a test double for SecretsClient. Set getFunc to override the
// response for password_secret resolution scenarios.
type mockSecretsClient struct {
	getFunc      func(ctx context.Context, in *privatev1.SecretsGetRequest, opts ...grpc.CallOption) (*privatev1.SecretsGetResponse, error)
	getCallCount int
}

func (m *mockSecretsClient) Get(ctx context.Context, in *privatev1.SecretsGetRequest, opts ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	m.getCallCount++
	return m.getFunc(ctx, in, opts...)
}

// newTestStorageTier builds a StorageTier fixture with one BackendAssociation per
// backendID given. Passing no backendIDs produces a tier with zero associations.
func newTestStorageTier(name string, backendIDs ...string) *privatev1.StorageTier {
	backends := make([]*privatev1.BackendAssociation, len(backendIDs))
	for i, id := range backendIDs {
		backends[i] = privatev1.BackendAssociation_builder{
			BackendId:            id,
			MaxReadBandwidthMbs:  100,
			MaxWriteBandwidthMbs: 100,
		}.Build()
	}
	return privatev1.StorageTier_builder{
		Metadata: privatev1.Metadata_builder{Name: name}.Build(),
		Spec: privatev1.StorageTierSpec_builder{
			Backends: backends,
			Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS,
		}.Build(),
	}.Build()
}

// testBackendUsername and testBackendPassword are fixture values, not real
// credentials — used to verify connection details round-trip through
// resolveTierDefinitions and the AAP extra_vars conversion unmodified.
const (
	testBackendUsername = "test-backend-user"
	testBackendPassword = "test-backend-password"
	// testSecretPassword is the fixture password returned from a referenced Secret
	// when a backend uses password_secret instead of an inline password.
	testSecretPassword = "test-secret-password"
)

// newTestStorageBackendGetResponseWithSecret builds a StorageBackendsGetResponse whose
// credentials carry a password_secret reference (id secretID) and no inline password —
// the shape a backend created with password_secret has.
func newTestStorageBackendGetResponseWithSecret(provider, secretID string) *privatev1.StorageBackendsGetResponse {
	return privatev1.StorageBackendsGetResponse_builder{
		Object: privatev1.StorageBackend_builder{
			Spec: privatev1.StorageBackendSpec_builder{
				Provider: provider,
				Endpoint: "https://" + provider + ".example.com",
				Credentials: privatev1.StorageBackendCredentials_builder{
					Username:       testBackendUsername,
					PasswordSecret: privatev1.SecretLocalReference_builder{Id: secretID}.Build(),
				}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}

// newTestStorageBackendGetResponse builds a StorageBackendsGetResponse fixture for
// the given provider, with a fixed endpoint/credentials pair.
func newTestStorageBackendGetResponse(provider string) *privatev1.StorageBackendsGetResponse {
	return privatev1.StorageBackendsGetResponse_builder{
		Object: privatev1.StorageBackend_builder{
			Spec: privatev1.StorageBackendSpec_builder{
				Provider: provider,
				Endpoint: "https://" + provider + ".example.com",
				Credentials: privatev1.StorageBackendCredentials_builder{
					Username: testBackendUsername,
					Password: testBackendPassword,
				}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}

// newTestCSPManagedBackendGetResponse builds a StorageBackendsGetResponse fixture
// for a CSP-managed backend (CspManaged: true, no Endpoint or Credentials).
func newTestCSPManagedBackendGetResponse(provider string) *privatev1.StorageBackendsGetResponse {
	return privatev1.StorageBackendsGetResponse_builder{
		Object: privatev1.StorageBackend_builder{
			Spec: privatev1.StorageBackendSpec_builder{
				Provider:   provider,
				CspManaged: true,
			}.Build(),
		}.Build(),
	}.Build()
}

// newTestCSPManagedBackendWithCredentialsGetResponse builds a
// StorageBackendsGetResponse fixture for a CSP-managed backend that also carries
// an endpoint, inline credentials, and a password_secret reference. None of it
// may be resolved or forwarded for a CSP-managed backend.
func newTestCSPManagedBackendWithCredentialsGetResponse(provider, secretID string) *privatev1.StorageBackendsGetResponse {
	return privatev1.StorageBackendsGetResponse_builder{
		Object: privatev1.StorageBackend_builder{
			Spec: privatev1.StorageBackendSpec_builder{
				Provider:   provider,
				CspManaged: true,
				Endpoint:   "https://" + provider + ".example.com",
				Credentials: privatev1.StorageBackendCredentials_builder{
					Username:       testBackendUsername,
					Password:       testBackendPassword,
					PasswordSecret: privatev1.SecretLocalReference_builder{Id: secretID}.Build(),
				}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}

// configureTwoProviderReadinessClients wires tier and backend API responses for
// readiness tests that exercise two registered storage providers.
func configureTwoProviderReadinessClients(r *StorageReconciler, registeredBackendCount int32) {
	r.TiersClient = &mockStorageTiersLister{
		listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
			return privatev1.StorageTiersListResponse_builder{
				Items: []*privatev1.StorageTier{
					newTestStorageTier("local", "backend-lvms"),
					newTestStorageTier("block", "backend-vast"),
				},
			}.Build(), nil
		},
	}
	r.BackendsClient = &mockStorageBackendsClient{
		listFunc: registeredBackendsClient(registeredBackendCount).listFunc,
		getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
			switch in.GetId() {
			case "backend-lvms":
				return newTestStorageBackendGetResponse("lvms"), nil
			case "backend-vast":
				return newTestStorageBackendGetResponse("vast"), nil
			default:
				return nil, status.Error(codes.NotFound, "not found")
			}
		},
	}
}

// configureTwoVastBackendsReadinessClients wires tier and backend API responses for
// readiness tests that exercise two VAST backends with the same provider.
func configureTwoVastBackendsReadinessClients(r *StorageReconciler, registeredBackendCount int32) {
	r.TiersClient = &mockStorageTiersLister{
		listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
			return privatev1.StorageTiersListResponse_builder{
				Items: []*privatev1.StorageTier{
					newTestStorageTier("local", "backend-vast-1"),
					newTestStorageTier("block", "backend-vast-2"),
				},
			}.Build(), nil
		},
	}
	r.BackendsClient = &mockStorageBackendsClient{
		listFunc: registeredBackendsClient(registeredBackendCount).listFunc,
		getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
			switch in.GetId() {
			case "backend-vast-1":
				return newTestStorageBackendGetResponse("vast"), nil
			case "backend-vast-2":
				return newTestStorageBackendGetResponse("vast"), nil
			default:
				return nil, status.Error(codes.NotFound, "not found")
			}
		},
	}
}

func newClusterOrder(name, namespace string, annotations map[string]string) *v1alpha1.ClusterOrder {
	return &v1alpha1.ClusterOrder{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   namespace,
			Annotations: annotations,
		},
		Spec: v1alpha1.ClusterOrderSpec{TemplateID: "test_template"},
	}
}

// capturingAAPClient is an AAP client that records the serialized resource of
// every job launch and reports launched jobs as pending.
type capturingAAPClient struct {
	mu        sync.Mutex
	resources []map[string]any
}

func (c *capturingAAPClient) GetTemplate(_ context.Context, templateName string) (*aap.Template, error) {
	return &aap.Template{ID: 1, Name: templateName, Type: aap.TemplateTypeJob}, nil
}

func (c *capturingAAPClient) LaunchJobTemplate(_ context.Context, req aap.LaunchJobTemplateRequest) (*aap.LaunchJobTemplateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	jobVars, _ := req.ExtraVars["osac_job_vars"].(map[string]any)
	resource, _ := jobVars["resource"].(map[string]any)
	c.resources = append(c.resources, resource)
	return &aap.LaunchJobTemplateResponse{JobID: len(c.resources)}, nil
}

func (c *capturingAAPClient) LaunchWorkflowTemplate(context.Context, aap.LaunchWorkflowTemplateRequest) (*aap.LaunchWorkflowTemplateResponse, error) {
	return nil, errors.New("workflow templates are not used in this test")
}

func (c *capturingAAPClient) GetJob(_ context.Context, jobID string) (*aap.Job, error) {
	var id int
	_, _ = fmt.Sscanf(jobID, "%d", &id)
	return &aap.Job{ID: id, Status: "pending"}, nil
}

func (c *capturingAAPClient) CancelJob(context.Context, string) error { return nil }

// launchFor returns the resource of the first job launched for the named
// object, or nil when none was launched.
func (c *capturingAAPClient) launchFor(name string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, resource := range c.resources {
		metadata, _ := resource["metadata"].(map[string]any)
		if metadata["name"] == name {
			return resource
		}
	}
	return nil
}

var _ = Describe("Storage Controller", func() {
	const (
		testNamespace     = "default"
		secretsNamespace  = "osac-system"
		pollInterval      = 1 * time.Second
		cacheSyncTimeout  = 5 * time.Second
		cacheSyncInterval = 10 * time.Millisecond
	)

	ctx := context.Background()

	BeforeEach(func() {
		ns := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: secretsNamespace},
		}
		if err := k8sClient.Create(ctx, ns); err != nil {
			Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
		}
	})

	DescribeTable("retries a failed hub guard through tenant storage",
		func(stage string, backend bool) {
			tenant := &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{
				Name: "hub-read-retry-" + stage, Namespace: testNamespace,
			}}
			Expect(k8sClient.Create(ctx, tenant)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, tenant))).To(Succeed())
			})

			version, err := provisioning.ComputeDesiredConfigVersion(provisioning.StorageTierDefinitionsFromContext(ctx))
			Expect(err).NotTo(HaveOccurred())
			jobs := &tenant.Status.ClusterStorageJobs
			if backend {
				jobs = &tenant.Status.StorageBackendJobs
			}
			*jobs = []v1alpha1.JobStatus{{
				JobID: "original", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning,
				Timestamp: metav1.NewTime(time.Now().Add(-provisioning.BackoffMaxDelay)), ConfigVersion: version,
			}}
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			provider := &mockProvisioningProvider{
				getProvisionStatusFunc: func(context.Context, client.Object, string) (provisioning.ProvisionStatus, error) {
					return provisioning.ProvisionStatus{
						State: v1alpha1.JobStateFailed, Message: "failed",
						Outputs: map[string]any{"osac_error": map[string]any{
							"message": provisioning.HubLookupFailureMessage, "retryable": true,
						}},
					}, nil
				},
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					return &provisioning.ProvisionResult{JobID: "retry", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, provider, pollInterval, provisioning.DefaultMaxJobHistory)
			reconcile := func() (ctrl.Result, error) {
				if backend {
					return r.handleBackendProvisioning(ctx, tenant)
				}
				return r.handleClusterStorageProvisioning(ctx, tenant, false)
			}
			result, err := reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(provisioning.IsRetryableHubLookupJob(&(*jobs)[0])).To(BeTrue())
			_, err = reconcile()
			Expect(err).NotTo(HaveOccurred())
			Expect(*jobs).To(HaveLen(2))
			Expect((*jobs)[1].JobID).To(Equal("retry"))
		},
		Entry("backend provisioning", "backend", true),
		Entry("cluster provisioning without a hub Secret", "cluster", false),
	)

	Context("Stage 1: Backend provisioning", func() {
		It("should skip reconciliation when Tenant is not Ready", func() {
			name := "storage-test-not-ready"
			tenant := &v1alpha1.Tenant{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: testNamespace,
				},
			}
			Expect(k8sClient.Create(ctx, tenant)).To(Succeed())

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				&mockProvisioningProvider{}, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			Eventually(func() error {
				return r.Client.Get(ctx, nn, &v1alpha1.Tenant{})
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.ProvisioningJobs).To(BeEmpty())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(cond).To(BeNil())
		})

		It("should trigger backend provisioning when hub Secret is missing", func() {
			name := "storage-test-no-secret"
			createReadyTenantForStorage(ctx, name, testNamespace)

			provider := &mockProvisioningProvider{}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.BackendsClient = registeredBackendsClient(1)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageBackendJobs).To(HaveLen(1))
			Expect(tenant.Status.StorageBackendJobs[0].Type).To(Equal(v1alpha1.JobTypeProvision))
			Expect(tenant.Status.StorageBackendJobs[0].JobID).To(Equal("mock-job-id"))

			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		})

		It("should set StorageBackendReady=True when hub Secret exists", func() {
			name := "storage-test-secret-exists"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).To(Equal(v1alpha1.TenantReasonFound))
		})

		It("should poll for a missing endpoint-only VAST NFS preparation without requiring a hub Secret", func() {
			name := "vast-nfs-preparation-poll"
			createReadyTenantForStorage(ctx, name, testNamespace)

			tier := newTestStorageTier("gold", "backend-vast")
			tier.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
			secrets := &preparationTestSecrets{}
			backendLookupErr := status.Error(codes.Unavailable, "fulfillment service down")
			backendLookupCalls := 0
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{Items: []*privatev1.StorageTier{tier}}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					backendLookupCalls++
					// Tier resolution must first succeed so the separate preparation
					// lookup can report its own transient failure distinctly.
					if backendLookupErr != nil && backendLookupCalls == 2 {
						return nil, backendLookupErr
					}
					return privatev1.StorageBackendsGetResponse_builder{
						Object: endpointOnlyVASTBackend("backend-vast", "vast-east"),
					}.Build(), nil
				},
			}
			r.VASTNFSSecretsClient = secrets

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			condition := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionFalse))
			Expect(condition.Reason).To(Equal(tenantReasonVASTNFSPreparationNotReady))
			Expect(condition.Message).To(ContainSubstring("Storage preparation readiness by backend"))
			Expect(tenant.Status.StorageBackends).To(ConsistOf(HaveField("Message", ContainSubstring("backend lookup unavailable"))))
			Expect(tenant.Status.StorageBackends[0].Message).NotTo(ContainSubstring("missing or invalid"))

			Eventually(func(g Gomega) {
				cachedTenant := &v1alpha1.Tenant{}
				g.Expect(indexedClient.Get(ctx, nn, cachedTenant)).To(Succeed())
				g.Expect(cachedTenant.Finalizers).To(ContainElement(storageFinalizer))
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

			backendLookupErr = nil
			result, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageBackends).To(ConsistOf(HaveField("Message", ContainSubstring("is missing or invalid"))))

			secrets.items = []*privatev1.Secret{{
				Id:       "vast-preparation",
				Metadata: privatev1.Metadata_builder{Tenant: "system", Name: "vast-nfs-preparation-poll--vast-east"}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}}
			result, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval), "a ready preparation can still be deleted")
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			condition = tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		})

		It("should notice a deleted VAST NFS preparation without any other event", func() {
			name := "vast-nfs-preparation-deleted"
			watchNamespace := "test-preparation-poll-ns"
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{Name: watchNamespace},
			}))).To(Succeed())

			localMgr, err := ctrl.NewManager(cfg, ctrl.Options{
				Scheme:     k8sClient.Scheme(),
				Metrics:    metricsserver.Options{BindAddress: "0"},
				Controller: ctrlconfig.Controller{SkipNameValidation: ptr.To(true)},
			})
			Expect(err).NotTo(HaveOccurred())
			mcMgr, err := mcmanager.WithMultiCluster(localMgr, nil)
			Expect(err).NotTo(HaveOccurred())

			secrets := &deletableVASTNFSSecret{name: name + "--vast-east"}
			secrets.exists.Store(true)
			var tierRemoved atomic.Bool
			r := NewStorageReconciler(
				mcMgr, watchNamespace, mcmanager.LocalCluster,
				nil, nil, 100*time.Millisecond, provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					if tierRemoved.Load() {
						return &privatev1.StorageTiersListResponse{}, nil
					}
					tier := newTestStorageTier("gold", "backend-vast")
					tier.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
					return privatev1.StorageTiersListResponse_builder{Items: []*privatev1.StorageTier{tier}}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return privatev1.StorageBackendsGetResponse_builder{
						Object: endpointOnlyVASTBackend("backend-vast", "vast-east"),
					}.Build(), nil
				},
			}
			r.VASTNFSSecretsClient = secrets
			Expect(r.SetupWithManager(mcMgr)).To(Succeed())

			createReadyTenantForStorage(ctx, name, watchNamespace)
			nn := types.NamespacedName{Name: name, Namespace: watchNamespace}
			DeferCleanup(func() {
				tenant := &v1alpha1.Tenant{}
				err := k8sClient.Get(ctx, nn, tenant)
				if apierrors.IsNotFound(err) {
					return
				}
				Expect(err).NotTo(HaveOccurred())
				tenant.Finalizers = nil
				Expect(k8sClient.Update(ctx, tenant)).To(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, tenant))).To(Succeed())
			})

			mgrCtx, stopMgr := context.WithCancel(ctx)
			stopped := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(stopped)
				Expect(mcMgr.Start(mgrCtx)).To(Or(BeNil(), MatchError(context.Canceled)))
			}()
			DeferCleanup(func() {
				stopMgr()
				<-stopped
			})

			backendReady := func(g Gomega) metav1.ConditionStatus {
				tenant := &v1alpha1.Tenant{}
				g.Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
				condition := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
				g.Expect(condition).NotTo(BeNil())
				return condition.Status
			}
			Eventually(backendReady, 10*time.Second, 50*time.Millisecond).Should(Equal(metav1.ConditionTrue))
			// Let the events of the controller's own writes pass first.
			Consistently(backendReady, time.Second, 50*time.Millisecond).Should(Equal(metav1.ConditionTrue))

			secrets.exists.Store(false)
			Eventually(backendReady, 5*time.Second, 50*time.Millisecond).Should(Equal(metav1.ConditionFalse))
			secrets.exists.Store(true)
			Eventually(backendReady, 5*time.Second, 50*time.Millisecond).Should(Equal(metav1.ConditionTrue))

			By("stopping the poll once no tier uses the backend")
			tierRemoved.Store(true)
			Eventually(func() int32 {
				before := secrets.reads.Load()
				time.Sleep(500 * time.Millisecond)
				return secrets.reads.Load() - before
			}, 5*time.Second, time.Millisecond).Should(BeZero())
		})

		It("should set StorageBackendReady=False with NoProvider and ClusterStorageReady=False when no tenant SCs exist", func() {
			name := "storage-test-no-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))

			Expect(tenant.Status.StorageClasses).To(BeNil())
		})

		It("should set ClusterStorageReady=False when no provider and no labeled SCs", func() {
			name := "storage-test-no-provider-no-sc"
			createReadyTenantForStorage(ctx, name, testNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))

			Expect(tenant.Status.StorageClasses).To(BeNil())
		})

		It("should preserve tenant controller fields when patching storage status", func() {
			name := "storage-test-patch-preserves-phase"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-tenant-sc", name, "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			Expect(tenant.Status.Phase).To(Equal(v1alpha1.TenantPhaseReady))
			Expect(tenant.Status.Namespace).To(Equal(name))

			Expect(tenant.Status.StorageClasses).To(HaveLen(1))
			Expect(tenant.Status.StorageClasses[0].Name).To(Equal(name + "-tenant-sc"))
		})

		It("should propagate trigger error without creating fake job", func() {
			name := "storage-test-prov-fail"
			createReadyTenantForStorage(ctx, name, testNamespace)

			provider := &mockProvisioningProvider{
				triggerProvisionFunc: func(_ context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					return nil, fmt.Errorf("AAP unreachable")
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.BackendsClient = registeredBackendsClient(1)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("AAP unreachable"))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageBackendJobs).To(BeEmpty())
		})
	})

	Context("Stage 2: Cluster storage provisioning", func() {
		It("should trigger cluster storage provisioning when Stage 1 complete but no SCs", func() {
			name := "storage-test-no-sc"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue))

			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(1))
			Expect(tenant.Status.ClusterStorageJobs[0].Type).To(Equal(v1alpha1.JobTypeProvision))
		})

		It("should set ClusterStorageReady=True when SCs are discovered", func() {
			name := "storage-test-sc-found"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue))

			Expect(tenant.Status.StorageClasses).To(HaveLen(1))
			Expect(tenant.Status.StorageClasses[0].Name).To(Equal(name + "-default-sc"))
			Expect(tenant.Status.StorageClasses[0].Tier).To(Equal("default"))
		})

		It("should set ClusterStorageReady=False and trigger provisioning when no tenant SCs exist and provider is configured", func() {
			name := "storage-test-default-only-with-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(clusterCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))

			Expect(tenant.Status.StorageClasses).To(BeNil())
			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(1))
		})

		It("should set ClusterStorageReady=False and trigger provisioning when provider configured but no tenant SCs", func() {
			name := "storage-test-no-tenant-sc-with-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(clusterCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))

			Expect(tenant.Status.StorageClasses).To(BeNil())
			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(1))
		})

		It("should set ClusterStorageReady=False and trigger provisioning when no SCs at all and provider is configured", func() {
			name := "storage-test-no-sc-with-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(clusterCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))

			Expect(tenant.Status.StorageClasses).To(BeNil())
			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(1))
		})

		It("should not trigger provisioning when tenant-specific SC exists and provider is configured", func() {
			name := "storage-test-tenant-sc-with-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-vast-sc", name, "default")

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue))

			Expect(tenant.Status.StorageClasses).To(HaveLen(1))
			Expect(tenant.Status.StorageClasses[0].Name).To(Equal(name + "-vast-sc"))

			Expect(tenant.Status.ClusterStorageJobs).To(BeEmpty())
		})

		It("should surface duplicate warnings in condition when some tiers resolve and others have duplicates", func() {
			name := "storage-test-mixed-tiers-with-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")
			createLabeledStorageClass(ctx, name+"-premium-sc-1", name, "premium")
			createLabeledStorageClass(ctx, name+"-premium-sc-2", name, "premium")

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(clusterCond.Message).To(ContainSubstring("default"))
			Expect(clusterCond.Message).To(ContainSubstring("premium"))
			Expect(clusterCond.Message).To(ContainSubstring("multiple tenant StorageClasses"))

			Expect(tenant.Status.StorageClasses).To(HaveLen(1))
			Expect(tenant.Status.StorageClasses[0].Tier).To(Equal("default"))
		})
	})

	Context("Tier resolution", func() {
		It("should resolve no StorageClasses when only tenant-labeled SCs are absent (no Default fallback)", func() {
			name := "storage-test-no-tenant-sc"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", "Default", "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			Expect(tenant.Status.StorageClasses).To(BeNil())
		})

		It("should resolve only tenant-specific SCs (unlabeled Default SCs ignored)", func() {
			name := "storage-test-tenant-priority"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", "Default", "default")
			createLabeledStorageClass(ctx, name+"-tenant-sc", name, "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			Expect(tenant.Status.StorageClasses).To(HaveLen(1))
			Expect(tenant.Status.StorageClasses[0].Name).To(Equal(name + "-tenant-sc"))
		})
	})

	Context("Tier definition validation", func() {
		It("should resolve provider and tier fields from the Tier and Backend APIs", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("fast", "backend-1")},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					Expect(in.GetId()).To(Equal("backend-1"))
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			defs, conns, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(HaveLen(1))
			Expect(defs[0].Name).To(Equal("fast"))
			Expect(defs[0].Protocol).To(Equal("nfs"))
			Expect(defs[0].Provider).To(Equal("vast"))
			Expect(defs[0].BackendID).To(Equal("backend-1"))
			Expect(defs[0].QosLimits.MaxReadBandwidthMBs).To(Equal(int32(100)))
			Expect(defs[0].QosLimits.MaxWriteBandwidthMBs).To(Equal(int32(100)))
			Expect(conns).To(HaveKeyWithValue("backend-1", provisioning.BackendConnection{
				Endpoint: "https://vast.example.com",
				Username: testBackendUsername,
				Password: testBackendPassword,
			}))
		})

		It("should resolve the backend password from the referenced Secret when the inline password is empty", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("fast", "backend-1")},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponseWithSecret("vast", "secret-1"), nil
				},
			}
			secretsClient := &mockSecretsClient{
				getFunc: func(_ context.Context, in *privatev1.SecretsGetRequest, _ ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
					Expect(in.GetId()).To(Equal("secret-1"))
					return privatev1.SecretsGetResponse_builder{
						Object: privatev1.Secret_builder{
							Type: privatev1.SecretType_SECRET_TYPE_VALUE,
							Data: map[string][]byte{"value": []byte(testSecretPassword)},
						}.Build(),
					}.Build(), nil
				},
			}

			defs, conns, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, secretsClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(HaveLen(1))
			Expect(secretsClient.getCallCount).To(Equal(1))
			Expect(conns).To(HaveKeyWithValue("backend-1", provisioning.BackendConnection{
				Endpoint: "https://vast.example.com",
				Username: testBackendUsername,
				Password: testSecretPassword,
			}))
		})

		It("should skip a backend whose password_secret is missing data[\"value\"], not provision an empty password", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("fast", "backend-1")},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponseWithSecret("vast", "secret-1"), nil
				},
			}
			secretsClient := &mockSecretsClient{
				getFunc: func(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
					return privatev1.SecretsGetResponse_builder{
						Object: privatev1.Secret_builder{
							Type: privatev1.SecretType_SECRET_TYPE_VALUE,
							Data: map[string][]byte{},
						}.Build(),
					}.Build(), nil
				},
			}

			defs, conns, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, secretsClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(BeEmpty())
			Expect(conns).NotTo(HaveKey("backend-1"))
		})

		It("should skip a backend using password_secret when no SecretsClient is configured", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("fast", "backend-1")},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponseWithSecret("vast", "secret-1"), nil
				},
			}

			defs, conns, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(BeEmpty())
			Expect(conns).NotTo(HaveKey("backend-1"))
		})

		It("should skip a tier with no backend association without failing", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("orphan"),
							newTestStorageTier("fast", "backend-1"),
						},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			defs, _, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(HaveLen(1))
			Expect(defs[0].Name).To(Equal("fast"))
			Expect(backendsClient.getCallCount).To(Equal(1))
		})

		It("should call the backend getter once per unique backend_id, not once per tier", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("fast", "backend-1"),
							newTestStorageTier("standard", "backend-1"),
						},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			defs, conns, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(HaveLen(2))
			Expect(backendsClient.getCallCount).To(Equal(1))
			Expect(conns).To(HaveLen(1))
			Expect(conns).To(HaveKey("backend-1"))
		})

		It("should skip only tiers referencing a NotFound backend, not the whole resolution", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("stale", "backend-gone"),
							newTestStorageTier("also-stale", "backend-gone"),
							newTestStorageTier("fast", "backend-1"),
						},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					if in.GetId() == "backend-gone" {
						return nil, status.Error(codes.NotFound, "storage backend not found")
					}
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			defs, conns, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(defs).To(HaveLen(1))
			Expect(defs[0].Name).To(Equal("fast"))
			Expect(conns).NotTo(HaveKey("backend-gone"))
			Expect(conns).To(HaveKey("backend-1"))
			Expect(backendsClient.getCallCount).To(Equal(2), "backend-gone should be fetched once (cached NotFound), backend-1 once")
		})

		It("should propagate a List error without swallowing it", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return nil, errors.New("list rpc failed")
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			_, _, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, nil)
			Expect(err).To(HaveOccurred())
		})

		It("should propagate a non-NotFound Get error without swallowing it", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("fast", "backend-1")},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return nil, status.Error(codes.Unavailable, "backend service down")
				},
			}

			_, _, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, nil)
			Expect(err).To(HaveOccurred())
		})

		It("should report a missing tier via Warning Event and the ClusterStorageReady condition", func() {
			name := "storage-test-missing-tier"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			fakeRecorder := events.NewFakeRecorder(100)
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("default", "backend-1"),
							newTestStorageTier("archive", "backend-1"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Eventually(fakeRecorder.Events).Should(Receive(And(
				ContainSubstring("Warning"),
				ContainSubstring(eventReasonMissingStorageTier),
				ContainSubstring(`tier "archive" has no StorageClass`),
			)))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Message).To(ContainSubstring(`tier "archive" has no StorageClass`))
		})

		It("should not report a missing tier when every defined tier has a matching StorageClass", func() {
			name := "storage-test-no-missing-tier"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			fakeRecorder := events.NewFakeRecorder(100)
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("default", "backend-1")},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Consistently(fakeRecorder.Events, 200*time.Millisecond).ShouldNot(Receive(
				ContainSubstring(eventReasonMissingStorageTier),
			))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Message).NotTo(ContainSubstring("has no StorageClass"))
		})

		It("should not report a missing tier when the Tier API name's case differs from the StorageClass label", func() {
			name := "storage-test-tier-case-mismatch"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			fakeRecorder := events.NewFakeRecorder(100)
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("Default", "backend-1")},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Consistently(fakeRecorder.Events, 200*time.Millisecond).ShouldNot(Receive(
				ContainSubstring(eventReasonMissingStorageTier),
			))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Message).NotTo(ContainSubstring("has no StorageClass"))
		})

		It("should skip tier validation entirely when TiersClient is nil", func() {
			name := "storage-test-no-tiers-client"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			fakeRecorder := events.NewFakeRecorder(100)
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = fakeRecorder

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Consistently(fakeRecorder.Events, 200*time.Millisecond).ShouldNot(Receive(
				ContainSubstring(eventReasonMissingStorageTier),
			))
		})

		It("should skip tier validation without panicking when BackendsClient is nil but TiersClient is set", func() {
			name := "storage-test-no-backends-getter"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			fakeRecorder := events.NewFakeRecorder(100)
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("default", "backend-1")},
					}.Build(), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			Expect(func() {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				Expect(err).NotTo(HaveOccurred())
			}).NotTo(Panic())

			Consistently(fakeRecorder.Events, 200*time.Millisecond).ShouldNot(Receive(
				ContainSubstring(eventReasonMissingStorageTier),
			))
		})

		It("should defer reconciliation and preserve existing storage status when tier resolution fails even without AAP providers", func() {
			name := "storage-test-tier-resolution-failure"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = events.NewFakeRecorder(100)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return nil, status.Error(codes.Unavailable, "fulfillment service unreachable")
				},
			}
			r.BackendsClient = registeredBackendsClient(0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal("TierResolutionFailed"))
			Expect(backendCond.Message).To(ContainSubstring("fulfillment service unreachable"))
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)).To(BeNil())
		})

		It("should call resolveTierDefinitions exactly once per handleUpdate invocation", func() {
			name := "storage-test-resolve-once"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("default", "backend-1")},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					// Use a non-VAST provider so this test measures tier
					// resolution without the separate VAST NFS preparation lookup.
					return newTestStorageBackendGetResponse("pure"), nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tiersClient
			r.BackendsClient = backendsClient

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			// Keep this unit of work scoped to a single handleUpdate call; the
			// handler should not write the finalizer as a side effect before tier
			// resolution is measured.
			controllerutil.AddFinalizer(tenant, storageFinalizer)
			_, err := r.handleUpdate(ctx, tenant)
			Expect(err).NotTo(HaveOccurred())
			Expect(tiersClient.listCallCount).To(Equal(1))
			Expect(backendsClient.getCallCount).To(Equal(1))
		})

		It("should not flag an ambiguous (duplicate StorageClass) tier as missing", func() {
			name := "storage-test-ambiguous-not-missing"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-fast-sc-1", name, "fast")
			createLabeledStorageClass(ctx, name+"-fast-sc-2", name, "fast")

			fakeRecorder := events.NewFakeRecorder(100)
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("fast", "backend-1"),
							newTestStorageTier("archive", "backend-1"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Eventually(fakeRecorder.Events).Should(Receive(And(
				ContainSubstring("Warning"),
				ContainSubstring(eventReasonMissingStorageTier),
				ContainSubstring(`tier "archive" has no StorageClass`),
			)))
			Consistently(fakeRecorder.Events, 200*time.Millisecond).ShouldNot(Receive(
				ContainSubstring(`tier "fast" has no StorageClass`),
			))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Message).To(ContainSubstring(`tier "archive" has no StorageClass`))
			Expect(cond.Message).NotTo(ContainSubstring(`tier "fast" has no StorageClass`))
		})

		It("should map each StorageProtocol enum value to its AAP-schema string", func() {
			Expect(storageProtocolToString(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)).To(Equal("nfs"))
			Expect(storageProtocolToString(privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK)).To(Equal("block"))
			Expect(storageProtocolToString(privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED)).To(BeEmpty())
		})

		It("should join a missing-tier message onto an existing condition message without a leading separator when condMsg is empty", func() {
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = events.NewFakeRecorder(100)
			instance := &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: "storage-test-empty-condmsg", Namespace: testNamespace}}

			result := r.appendMissingTierWarnings(
				instance,
				[]provisioning.TierDefinition{{Name: "archive"}},
				nil, nil, "",
			)

			Expect(result).To(Equal(`tier "archive" has no StorageClass`))
		})

		It("should resolve a cspManaged backend into cspDefinitions, skip SecretsClient, and omit it from connections", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("gold", "backend-csp"),
							newTestStorageTier("silver", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					Expect(in.GetId()).To(Equal("backend-csp"))
					return newTestCSPManagedBackendGetResponse("ceph"), nil
				},
			}
			secretsClient := &mockSecretsClient{
				getFunc: func(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
					Fail("SecretsClient.Get must not be called for a cspManaged backend")
					return nil, nil
				},
			}

			osacDefs, cspDefs, conns, skipped, err := resolveTierDefinitionsWithStatus(ctx, tiersClient, backendsClient, secretsClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(BeFalse())
			Expect(backendsClient.getCallCount).To(Equal(1))
			Expect(secretsClient.getCallCount).To(Equal(0))
			Expect(osacDefs).To(BeEmpty())
			Expect(cspDefs).To(HaveLen(2))
			Expect(cspDefs[0].Name).To(Equal("gold"))
			Expect(cspDefs[0].Provider).To(Equal("ceph"))
			Expect(cspDefs[0].BackendID).To(Equal("backend-csp"))
			Expect(cspDefs[1].Name).To(Equal("silver"))
			Expect(conns).To(BeEmpty())
		})

		It("should resolve STORAGE_PROTOCOL_UNSPECIFIED to an empty protocol for both cspManaged and OSAC-managed tiers", func() {
			cspTier := newTestStorageTier("csp-unspecified", "backend-csp")
			cspTier.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED)
			osacTier := newTestStorageTier("osac-unspecified", "backend-vast")
			osacTier.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_UNSPECIFIED)

			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{cspTier, osacTier},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-csp":
						return newTestCSPManagedBackendGetResponse("ceph"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					default:
						return nil, status.Error(codes.NotFound, "not found")
					}
				},
			}

			osacDefs, cspDefs, _, skipped, err := resolveTierDefinitionsWithStatus(ctx, tiersClient, backendsClient, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(BeFalse())
			Expect(cspDefs).To(HaveLen(1))
			Expect(cspDefs[0].Name).To(Equal("csp-unspecified"))
			Expect(cspDefs[0].Protocol).To(Equal(""))
			Expect(osacDefs).To(HaveLen(1))
			Expect(osacDefs[0].Name).To(Equal("osac-unspecified"))
			Expect(osacDefs[0].Protocol).To(Equal(""))
		})

		It("should inject only non-CSP tiers and backends into AAP context when comingled tiers are resolved", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-gold", "backend-csp"),
							newTestStorageTier("osac-fast", "backend-vast"),
						},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-csp":
						return newTestCSPManagedBackendGetResponse("ceph"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					default:
						return nil, status.Error(codes.NotFound, "not found")
					}
				},
			}
			secretsClient := &mockSecretsClient{
				getFunc: func(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
					Fail("SecretsClient.Get must not be called when inline password is set or backend is cspManaged")
					return nil, nil
				},
			}

			injectedCtx, osacTiers, cspTiers, skipped, err := resolveAndPartitionTierContext(ctx, tiersClient, backendsClient, secretsClient, "tenant", "test-tenant")
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(BeFalse())
			Expect(osacTiers).To(HaveLen(1))
			Expect(osacTiers[0].Name).To(Equal("osac-fast"))
			Expect(cspTiers).To(HaveLen(1))
			Expect(cspTiers[0].Name).To(Equal("csp-gold"))

			ctxTiers := provisioning.StorageTierDefinitionsFromContext(injectedCtx)
			Expect(ctxTiers).To(HaveLen(1))
			Expect(ctxTiers[0].Name).To(Equal("osac-fast"))

			ctxConns := provisioning.StorageBackendConnectionsFromContext(injectedCtx)
			Expect(ctxConns).To(HaveLen(1))
			Expect(ctxConns).To(HaveKeyWithValue("backend-vast", provisioning.BackendConnection{
				Endpoint: "https://vast.example.com",
				Username: testBackendUsername,
				Password: testBackendPassword,
			}))
			Expect(ctxConns).NotTo(HaveKey("backend-csp"))
		})

		It("should skip secret resolution and exclude cspManaged=true VAST backends configured with inline password or password_secret, while preserving OSAC-managed caller behavior", func() {
			tiersClient := &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-vast-inline", "be-csp-vast-inline"),
							newTestStorageTier("csp-vast-secret", "be-csp-vast-secret"),
							newTestStorageTier("osac-vast", "be-osac-vast"),
						},
					}.Build(), nil
				},
			}
			backendsClient := &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "be-csp-vast-inline":
						return privatev1.StorageBackendsGetResponse_builder{
							Object: privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "vast",
									CspManaged: true,
									Endpoint:   "https://csp-vast-inline.example.com",
									Credentials: privatev1.StorageBackendCredentials_builder{
										Username: testBackendUsername,
										Password: testBackendPassword,
									}.Build(),
								}.Build(),
							}.Build(),
						}.Build(), nil
					case "be-csp-vast-secret":
						return privatev1.StorageBackendsGetResponse_builder{
							Object: privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "vast",
									CspManaged: true,
									Endpoint:   "https://csp-vast-secret.example.com",
									Credentials: privatev1.StorageBackendCredentials_builder{
										Username:       testBackendUsername,
										PasswordSecret: privatev1.SecretLocalReference_builder{Id: "csp-vast-secret-id"}.Build(),
									}.Build(),
								}.Build(),
							}.Build(),
						}.Build(), nil
					case "be-osac-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					default:
						return nil, status.Error(codes.NotFound, "not found")
					}
				},
			}
			secretsClient := &mockSecretsClient{
				getFunc: func(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
					Fail("SecretsClient.Get must not be called for cspManaged VAST backends even when password_secret is set")
					return nil, nil
				},
			}

			osacDefs, cspDefs, conns, skipped, err := resolveTierDefinitionsWithStatus(ctx, tiersClient, backendsClient, secretsClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(BeFalse())
			Expect(secretsClient.getCallCount).To(Equal(0))
			Expect(osacDefs).To(HaveLen(1))
			Expect(osacDefs[0].Name).To(Equal("osac-vast"))
			Expect(cspDefs).To(HaveLen(2))
			Expect(cspDefs[0].Name).To(Equal("csp-vast-inline"))
			Expect(cspDefs[1].Name).To(Equal("csp-vast-secret"))
			Expect(conns).To(HaveLen(1))
			Expect(conns).To(HaveKey("be-osac-vast"))
			Expect(conns).NotTo(HaveKey("be-csp-vast-inline"))
			Expect(conns).NotTo(HaveKey("be-csp-vast-secret"))

			// Verify shared OSAC-managed callers (resolveTierDefinitions and resolveAndPartitionTierContext)
			// return and inject only the cspManaged=false tier and connection.
			callerDefs, callerConns, err := resolveTierDefinitions(ctx, tiersClient, backendsClient, secretsClient)
			Expect(err).NotTo(HaveOccurred())
			Expect(callerDefs).To(Equal(osacDefs))
			Expect(callerConns).To(Equal(conns))

			partCtx, partOSAC, partCSP, partSkipped, err := resolveAndPartitionTierContext(ctx, tiersClient, backendsClient, secretsClient, "computeInstance", "test-ci")
			Expect(err).NotTo(HaveOccurred())
			Expect(partSkipped).To(BeFalse())
			Expect(partOSAC).To(Equal(osacDefs))
			Expect(partCSP).To(Equal(cspDefs))
			Expect(provisioning.StorageTierDefinitionsFromContext(partCtx)).To(Equal(osacDefs))
			Expect(provisioning.StorageBackendConnectionsFromContext(partCtx)).To(Equal(conns))
		})
	})

	Context("Tier definitions in AAP extra_vars context", func() {
		tierDefsTiersClient := func() *mockStorageTiersLister {
			return &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("fast", "backend-1")},
					}.Build(), nil
				},
			}
		}
		tierDefsBackendsClient := func() *mockStorageBackendsClient {
			return &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}
		}

		It("should inject storage_tier_definitions into context before handleBackendProvisioning (Stage 1)", func() {
			name := "storage-test-tier-ctx-backend-provisioning"
			createReadyTenantForStorage(ctx, name, testNamespace)

			var gotTiers []provisioning.TierDefinition
			var sawTiers bool
			provider := &mockProvisioningProvider{
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					gotTiers = provisioning.StorageTierDefinitionsFromContext(ctx)
					sawTiers = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			backendsClient := tierDefsBackendsClient()
			backendsClient.listFunc = registeredBackendsClient(1).listFunc
			r.BackendsClient = backendsClient

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(sawTiers).To(BeTrue())
			Expect(gotTiers).To(HaveLen(1))
			Expect(gotTiers[0].Name).To(Equal("fast"))
		})

		It("should inject storage_tier_definitions into context before handleClusterStorageProvisioning (Stage 2)", func() {
			name := "storage-test-tier-ctx-cluster-provisioning"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			var gotTiers []provisioning.TierDefinition
			var sawTiers bool
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					gotTiers = provisioning.StorageTierDefinitionsFromContext(ctx)
					sawTiers = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(sawTiers).To(BeTrue())
			Expect(gotTiers).To(HaveLen(1))
			Expect(gotTiers[0].Name).To(Equal("fast"))
		})

		It("should inject storage_backend_connections into context alongside storage_tier_definitions", func() {
			name := "storage-test-backend-conn-ctx"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			var gotConns map[string]provisioning.BackendConnection
			var sawConns bool
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					gotConns = provisioning.StorageBackendConnectionsFromContext(ctx)
					sawConns = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(sawConns).To(BeTrue())
			Expect(gotConns).To(HaveKeyWithValue("backend-1", provisioning.BackendConnection{
				Endpoint: "https://vast.example.com",
				Username: testBackendUsername,
				Password: testBackendPassword,
			}))
		})

		It("should inject storage_tier_definitions into context before handleBackendDeprovisioning (delete path)", func() {
			name := "storage-test-tier-ctx-backend-deprovisioning"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			var gotTiers []provisioning.TierDefinition
			var sawTiers bool
			provider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerDeprovisionFunc: func(ctx context.Context, resource client.Object, provisionJobs []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					gotTiers = provisioning.StorageTierDefinitionsFromContext(ctx)
					sawTiers = true
					return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "mock-deprovision-job-id", BlockDeletionOnFailure: true}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(sawTiers).To(BeTrue())
			}).Should(Succeed())

			Expect(gotTiers).To(HaveLen(1))
			Expect(gotTiers[0].Name).To(Equal("fast"))
		})

		It("should inject storage_tier_definitions into context before handleClusterStorageDeprovisioning (delete path)", func() {
			name := "storage-test-tier-ctx-cluster-deprovisioning"
			createReadyTenantForStorage(ctx, name, testNamespace)

			var gotTiers []provisioning.TierDefinition
			var sawTiers bool
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerDeprovisionFunc: func(ctx context.Context, resource client.Object, provisionJobs []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					gotTiers = provisioning.StorageTierDefinitionsFromContext(ctx)
					sawTiers = true
					return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "mock-deprovision-job-id", BlockDeletionOnFailure: true}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(sawTiers).To(BeTrue())
			}).Should(Succeed())

			Expect(gotTiers).To(HaveLen(1))
			Expect(gotTiers[0].Name).To(Equal("fast"))
		})
	})

	Context("CSI driver install flag in AAP extra_vars context", func() {
		tierDefsTiersClient := func() *mockStorageTiersLister {
			return &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("fast", "backend-1")},
					}.Build(), nil
				},
			}
		}
		tierDefsBackendsClient := func() *mockStorageBackendsClient {
			return &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("vast"), nil
				},
			}
		}

		It("should pass csi_driver_install_enabled to the backend provision job when enabled (Stage 1)", func() {
			name := "storage-test-csi-install-flag-backend"
			createReadyTenantForStorage(ctx, name, testNamespace)

			var gotExtraVars map[string]any
			var sawFlag bool
			provider := &mockProvisioningProvider{
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					gotExtraVars = provisioning.AAPExtraVarsFromContext(ctx)
					sawFlag = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			backendsClient := tierDefsBackendsClient()
			backendsClient.listFunc = registeredBackendsClient(1).listFunc
			r.BackendsClient = backendsClient
			r.VMaaSCSIDriverInstallEnabled = true

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(sawFlag).To(BeTrue())
			Expect(gotExtraVars).To(HaveKeyWithValue("csi_driver_install_enabled", true))
		})

		It("should pass csi_driver_install_enabled to the cluster storage job when enabled (Stage 2)", func() {
			name := "storage-test-csi-install-flag-cluster"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			var gotExtraVars map[string]any
			var sawFlag bool
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					gotExtraVars = provisioning.AAPExtraVarsFromContext(ctx)
					sawFlag = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()
			r.VMaaSCSIDriverInstallEnabled = true

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(sawFlag).To(BeTrue())
			Expect(gotExtraVars).To(HaveKeyWithValue("csi_driver_install_enabled", true))
		})

		It("should not pass csi_driver_install_enabled when the gate is disabled", func() {
			name := "storage-test-csi-install-flag-disabled"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			var sawFlag bool
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					Expect(provisioning.AAPExtraVarsFromContext(ctx)).To(BeNil())
					sawFlag = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(sawFlag).To(BeTrue())
		})

		It("should dispatch the cluster-storage job when every tier resolved and none ran", func() {
			name := "storage-test-csi-first-dispatch"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-fast-sc", name, "fast")
			waitForStorageClassInCache(name + "-fast-sc")

			var gotExtraVars map[string]any
			var sawDispatch bool
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					gotExtraVars = provisioning.AAPExtraVarsFromContext(ctx)
					sawDispatch = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()
			r.VMaaSCSIDriverInstallEnabled = true

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// The first dispatch is guaranteed regardless of tier resolution:
			// the job installs the driver and its class management no-ops.
			Expect(sawDispatch).To(BeTrue())
			Expect(gotExtraVars).To(HaveKeyWithValue("csi_driver_install_enabled", true))
		})

		It("should not dispatch again when every tier resolved and a job completed", func() {
			name := "storage-test-csi-install-no-redispatch"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-fast-sc", name, "fast")
			waitForStorageClassInCache(name + "-fast-sc")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			tenant.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
				JobID:     "completed-cluster-storage",
				Type:      v1alpha1.JobTypeProvision,
				State:     v1alpha1.JobStateSucceeded,
				Timestamp: metav1.Now(),
			}}
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())
			// The reconciler reads the tenant through the cached client, and
			// this spec's dispatch decision depends on the seeded terminal
			// job being visible there; wait for the cache to catch up so the
			// reconcile observes the job instead of racing the watch.
			Eventually(func(g Gomega) {
				cached := &v1alpha1.Tenant{}
				g.Expect(testMcManager.GetLocalManager().GetClient().Get(ctx, nn, cached)).To(Succeed())
				g.Expect(cached.Status.ClusterStorageJobs).To(HaveLen(1))
				g.Expect(cached.Status.ClusterStorageJobs[0].State).To(Equal(v1alpha1.JobStateSucceeded))
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

			var sawDispatch bool
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					sawDispatch = true
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()
			r.VMaaSCSIDriverInstallEnabled = true

			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(sawDispatch).To(BeFalse())
		})

		It("should not re-dispatch for a deleted StorageClass when the config version is unchanged", func() {
			name := "storage-test-csi-first-dispatch-then-drift"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-fast-sc", name, "fast")
			waitForStorageClassInCache(name + "-fast-sc")

			var dispatches int
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					dispatches++
					return &provisioning.ProvisionResult{JobID: "cluster-storage-job", InitialState: v1alpha1.JobStatePending}, nil
				},
				getProvisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					return provisioning.ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateSucceeded}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()
			r.VMaaSCSIDriverInstallEnabled = true

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(dispatches).To(Equal(1))

			// Drive the first dispatch's job to success and wait for the cache.
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				cached := &v1alpha1.Tenant{}
				g.Expect(testMcManager.GetLocalManager().GetClient().Get(ctx, nn, cached)).To(Succeed())
				g.Expect(cached.Status.ClusterStorageJobs).To(HaveLen(1))
				g.Expect(cached.Status.ClusterStorageJobs[0].State).To(Equal(v1alpha1.JobStateSucceeded))
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

			// A StorageClass goes missing after the job succeeded. The config
			// version is unchanged (the tier definitions did not change), and
			// a succeeded job for that version marks the work applied — so no
			// dispatch fires. Drift of applied state is not self-healed; it
			// matches the framework-wide memoized edge-triggering and the
			// normal class-management path, which behaves identically.
			sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name + "-fast-sc"}}
			Expect(k8sClient.Delete(ctx, sc)).To(Succeed())
			Eventually(func() error {
				return testMcManager.GetLocalManager().GetClient().Get(ctx,
					client.ObjectKey{Name: name + "-fast-sc"}, &storagev1.StorageClass{})
			}, 5*time.Second, 10*time.Millisecond).ShouldNot(Succeed())

			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(dispatches).To(Equal(1))
		})

		It("should retry a failed cluster-storage job once the backend is ready", func() {
			name := "storage-test-csi-failed-job-retry"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecretForBackend(ctx, name, "backend-1", "vast", secretsNamespace)
			createLabeledStorageClass(ctx, name+"-fast-sc", name, "fast")
			waitForStorageClassInCache(name + "-fast-sc")

			var dispatches int
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					dispatches++
					return &provisioning.ProvisionResult{JobID: fmt.Sprintf("cluster-storage-job-%d", dispatches), InitialState: v1alpha1.JobStatePending}, nil
				},
				getProvisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					if jobID == "cluster-storage-job-1" {
						return provisioning.ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateFailed, Message: "transient failure"}, nil
					}
					return provisioning.ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateSucceeded}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = tierDefsTiersClient()
			r.BackendsClient = tierDefsBackendsClient()
			r.VMaaSCSIDriverInstallEnabled = true

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(dispatches).To(Equal(1))

			// Drive the first job to failure and wait for the cache.
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				cached := &v1alpha1.Tenant{}
				g.Expect(testMcManager.GetLocalManager().GetClient().Get(ctx, nn, cached)).To(Succeed())
				g.Expect(cached.Status.ClusterStorageJobs).To(HaveLen(1))
				g.Expect(cached.Status.ClusterStorageJobs[0].State).To(Equal(v1alpha1.JobStateFailed))
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

			// Age the failure past the backoff window: the backend is ready
			// (hub Secret exists), so the lifecycle must relaunch the job.
			aged := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, aged)).To(Succeed())
			jobs := aged.Status.ClusterStorageJobs
			Expect(jobs).To(HaveLen(1))
			jobs[0].Timestamp = metav1.NewTime(time.Now().Add(-24 * time.Hour))
			aged.Status.ClusterStorageJobs = jobs
			Expect(k8sClient.Status().Update(ctx, aged)).To(Succeed())
			Eventually(func(g Gomega) {
				cached := &v1alpha1.Tenant{}
				g.Expect(testMcManager.GetLocalManager().GetClient().Get(ctx, nn, cached)).To(Succeed())
				g.Expect(cached.Status.ClusterStorageJobs[0].Timestamp.Time).To(BeTemporally("<", time.Now().Add(-time.Hour)))
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(dispatches).To(Equal(2), "a failed job with a ready backend must be retried")

			// The retry converges: no further dispatches once it succeeds.
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				cached := &v1alpha1.Tenant{}
				g.Expect(testMcManager.GetLocalManager().GetClient().Get(ctx, nn, cached)).To(Succeed())
				g.Expect(cached.Status.ClusterStorageJobs).To(HaveLen(2))
				g.Expect(cached.Status.ClusterStorageJobs[1].State).To(Equal(v1alpha1.JobStateSucceeded))
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(dispatches).To(Equal(2))
		})
	})

	Context("Tier resolution failure guard", func() {
		// These tests verify that when TiersClient and BackendsClient are both
		// configured but tier resolution fails (e.g. fulfillment service down),
		// the storage reconciler does NOT proceed to call AAP provisioning
		// providers — matching the guard already present in handleCaaSDelete
		// (OSAC-4855) but extending it to the provisioning (update) paths.

		It("should not call ClusterStorageProvider when tier resolution fails", func() {
			name := "storage-test-guard-cluster-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			triggerCount := 0
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(_ context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					triggerCount++
					return &provisioning.ProvisionResult{JobID: "should-not-run", InitialState: v1alpha1.JobStatePending}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return nil, status.Error(codes.Unavailable, "fulfillment service unreachable")
				},
			}
			r.BackendsClient = registeredBackendsClient(0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval),
				"should requeue so the controller retries when the fulfillment service recovers")
			Expect(triggerCount).To(Equal(0),
				"AAP must not be called when tier resolution failed and a provider is configured")

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal("TierResolutionFailed"))
			Expect(backendCond.Message).To(ContainSubstring("fulfillment service unreachable"),
				"condition message should carry the actual resolution error")
		})

		It("should not call BackendProvider when tier resolution fails", func() {
			name := "storage-test-guard-backend-provider"
			createReadyTenantForStorage(ctx, name, testNamespace)

			triggerCount := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(_ context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					triggerCount++
					return &provisioning.ProvisionResult{JobID: "should-not-run", InitialState: v1alpha1.JobStatePending}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return nil, status.Error(codes.Unauthenticated, "token expired")
				},
			}
			r.BackendsClient = registeredBackendsClient(1)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(triggerCount).To(Equal(0),
				"BackendProvider AAP must not be called when tier resolution failed")

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal("TierResolutionFailed"))
			Expect(backendCond.Message).To(ContainSubstring("token expired"),
				"condition message should carry the actual resolution error")
		})

		It("should proceed normally when tier clients are nil (backward compat)", func() {
			name := "storage-test-guard-nil-clients"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			// TiersClient and BackendsClient are nil — pre-tier-API environment

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue),
				"backward compatibility: nil tier clients must not block StorageClass resolution")
		})

		It("should not block deletion when tier resolution fails", func() {
			name := "storage-test-guard-delete-unblocked"
			createReadyTenantForStorage(ctx, name, testNamespace)

			// Use no providers so deletion proceeds without AAP job polling,
			// matching the existing "should run deletion even when class
			// provider is nil" pattern. handleDelete skips deprovisioning
			// and removes the finalizer despite the tier resolution error.
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return nil, status.Error(codes.Unavailable, "fulfillment service unreachable")
				},
			}
			r.BackendsClient = registeredBackendsClient(0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			// First reconcile adds finalizer; no providers configured so no
			// guard triggers and the reconcile completes normally.
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, reconcileErr := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(reconcileErr).NotTo(HaveOccurred(),
					"tier resolution failure must not block finalizer removal during deletion")

				t := &v1alpha1.Tenant{}
				getErr := k8sClient.Get(ctx, nn, t)
				g.Expect(client.IgnoreNotFound(getErr)).To(Succeed())
				if getErr == nil {
					g.Expect(t.Finalizers).NotTo(ContainElement(storageFinalizer))
				}
			}).Should(Succeed())
		})

		It("should retain finalizer and requeue when tier resolution fails during deletion with providers configured", func() {
			name := "storage-test-guard-delete-retain-finalizer"
			createReadyTenantForStorage(ctx, name, testNamespace)

			fakeRecorder := events.NewFakeRecorder(100)
			deprovTriggers := 0
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovTriggers++
					return &provisioning.DeprovisionResult{
						Action:                 provisioning.DeprovisionTriggered,
						JobID:                  "should-not-run-deprov",
						BlockDeletionOnFailure: true,
					}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return nil, status.Error(codes.Unavailable, "fulfillment service unreachable")
				},
			}
			r.BackendsClient = registeredBackendsClient(0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			// First reconcile: handleUpdate guard triggers (tier err + provider),
			// but the finalizer is added before the guard.
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			co := newClusterOrder("co-guard-del-"+name, testNamespace, map[string]string{
				osacTenantKey: name,
			})
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() {
				updated := &v1alpha1.ClusterOrder{}
				if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updated); err == nil {
					if controllerutil.RemoveFinalizer(updated, clusterStorageFinalizer) {
						Expect(k8sClient.Update(ctx, updated)).To(Succeed())
					}
				}
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed())
			})
			waitForIndexedClientObject(co)

			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
			Eventually(func(g Gomega) {
				t := &v1alpha1.Tenant{}
				g.Expect(indexedClient.Get(ctx, nn, t)).To(Succeed())
				g.Expect(t.DeletionTimestamp.IsZero()).To(BeFalse())
			}).Should(Succeed())

			// Reconcile with DeletionTimestamp set: tier resolution still fails,
			// so handleDelete retains the finalizer and requeues instead of
			// stripping CaaS ClusterOrder finalizers or launching AAP deprovisioning
			// without backend connections.
			Eventually(func(g Gomega) {
				deleteResult, reconcileErr := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(reconcileErr).NotTo(HaveOccurred())
				g.Expect(deleteResult.RequeueAfter).To(Equal(pollInterval),
					"should requeue at poll interval so the controller retries when the fulfillment service recovers")

				t := &v1alpha1.Tenant{}
				g.Expect(k8sClient.Get(ctx, nn, t)).To(Succeed())
				g.Expect(t.Finalizers).To(ContainElement(storageFinalizer),
					"finalizer must be retained — deprovisioning deferred until tier resolution recovers")

				updatedCO := &v1alpha1.ClusterOrder{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				g.Expect(updatedCO.Finalizers).To(ContainElement(clusterStorageFinalizer),
					"CaaS ClusterOrder finalizer must be retained when tier resolution fails during tenant deletion")
			}).Should(Succeed())

			var recordedEvents []string
			for len(fakeRecorder.Events) > 0 {
				recordedEvents = append(recordedEvents, <-fakeRecorder.Events)
			}
			Expect(recordedEvents).To(ContainElement(And(
				ContainSubstring("TierResolutionFailed"),
				ContainSubstring("Storage tier resolution failed during deletion, deferring deprovisioning"),
			)))

			Expect(deprovTriggers).To(Equal(0),
				"deprovisioning AAP must not be called when tier resolution failed during deletion")
		})
	})

	Context("Finalizer and deletion", func() {
		It("should add storage finalizer on first reconcile", func() {
			name := "storage-test-finalizer"
			createReadyTenantForStorage(ctx, name, testNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))
		})

		It("should run deletion even when class provider is nil", func() {
			name := "storage-test-delete-no-class"
			createReadyTenantForStorage(ctx, name, testNamespace)

			backendProvider := &mockProvisioningProvider{name: "backend-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())

				t := &v1alpha1.Tenant{}
				err = k8sClient.Get(ctx, nn, t)
				g.Expect(client.IgnoreNotFound(err)).To(Succeed())
				if err == nil {
					g.Expect(t.Finalizers).NotTo(ContainElement(storageFinalizer))
				}
			}).Should(Succeed())
		})

		It("should remove the finalizer during deletion when only TiersClient is set (partial-client backward compat)", func() {
			name := "storage-test-delete-partial-client"
			createReadyTenantForStorage(ctx, name, testNamespace)

			backendProvider := &mockProvisioningProvider{name: "backend-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			// TiersClient is set but BackendsClient is nil — resolveAndPartitionTierContext
			// requires both to attempt resolution, so it skips and returns nil error.
			// This covers the partial-client misconfiguration path: no tier resolution
			// is attempted, no error is raised, and deletion proceeds normally.
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return nil, status.Error(codes.Unavailable, "fulfillment service unreachable")
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred(),
					"partial client config (TiersClient only) must not block finalizer removal during deletion")

				t := &v1alpha1.Tenant{}
				err = k8sClient.Get(ctx, nn, t)
				g.Expect(client.IgnoreNotFound(err)).To(Succeed())
				if err == nil {
					g.Expect(t.Finalizers).NotTo(ContainElement(storageFinalizer))
				}
			}).Should(Succeed())
		})
	})

	Context("Management state", func() {
		It("should skip reconciliation when Unmanaged", func() {
			name := "storage-test-unmanaged"
			tenant := &v1alpha1.Tenant{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: testNamespace,
					Annotations: map[string]string{
						osacManagementStateAnnotation: ManagementStateUnmanaged,
					},
				},
			}
			Expect(k8sClient.Create(ctx, tenant)).To(Succeed())

			Eventually(func() error {
				t := &v1alpha1.Tenant{}
				return k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, t)
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: testNamespace}, tenant)).To(Succeed())
			tenant.Status.Phase = v1alpha1.TenantPhaseReady
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			provider := &mockProvisioningProvider{}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.ProvisioningJobs).To(BeEmpty())
			Expect(tenant.Status.StorageBackendJobs).To(BeEmpty())
			Expect(tenant.Status.ClusterStorageJobs).To(BeEmpty())
			Expect(tenant.Finalizers).NotTo(ContainElement(storageFinalizer))
		})
	})

	Context("Job array isolation", func() {
		It("should place backend jobs in StorageBackendJobs array", func() {
			name := "storage-test-backend-array"
			createReadyTenantForStorage(ctx, name, testNamespace)

			provider := &mockProvisioningProvider{}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.BackendsClient = registeredBackendsClient(1)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageBackendJobs).To(HaveLen(1))
			Expect(tenant.Status.StorageBackendJobs[0].Type).To(Equal(v1alpha1.JobTypeProvision))
			Expect(tenant.Status.ProvisioningJobs).To(BeEmpty())
			Expect(tenant.Status.ClusterStorageJobs).To(BeEmpty())
		})

		It("should place cluster storage jobs in ClusterStorageJobs array", func() {
			name := "storage-test-cs-array"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(1))
			Expect(tenant.Status.ClusterStorageJobs[0].Type).To(Equal(v1alpha1.JobTypeProvision))
			Expect(tenant.Status.ProvisioningJobs).To(BeEmpty())
			Expect(tenant.Status.StorageBackendJobs).To(BeEmpty())
		})
	})

	Context("Cluster storage failure", func() {
		It("should record failed cluster storage provisioning job", func() {
			name := "storage-test-cs-fail"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(_ context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					return nil, fmt.Errorf("cluster storage template not found")
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("cluster storage template not found"))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.ClusterStorageJobs).To(BeEmpty())
		})
	})

	Context("Backend condition transition", func() {
		It("should transition StorageBackendReady from True to False when hub Secret disappears", func() {
			name := "storage-test-backend-transition"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionTrue))

			secret := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      fmt.Sprintf("lvms-tenant-config-%s", name),
				Namespace: secretsNamespace,
			}, secret)).To(Succeed())
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())

			provider := &mockProvisioningProvider{}
			r2 := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				provider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
				_, err := r2.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())

				g.Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
				cond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
				g.Expect(cond).NotTo(BeNil())
				g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			}, 5*time.Second, 100*time.Millisecond).Should(Succeed())
		})
	})

	Context("hubSecretExists tenant scoping", func() {
		It("should return true for the correct tenant and false for others", func() {
			tenantA := "storage-test-tenant-a"
			tenantB := "storage-test-tenant-b"

			// Create a secret for tenant A
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("vast-tenant-config-%s-backend-123", tenantA),
					Namespace: secretsNamespace,
					Labels: map[string]string{
						osacTenantKey:             tenantA,
						osacStorageProviderLabel:  "vast",
						osacStorageBackendIDLabel: "backend-123",
					},
				},
				StringData: map[string]string{
					"provider": "vast",
				},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			waitForIndexedClientObject(secret)
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secret))).To(Succeed())
			})

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			// Tenant A should find its secret
			found, err := r.hubSecretExists(ctx, tenantA)
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue(), "expected hub secret to be found for tenant A")

			// Tenant B should NOT find the secret (different tenant)
			found, err = r.hubSecretExists(ctx, tenantB)
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeFalse(), "expected hub secret NOT to be found for tenant B")
		})
	})

	Context("Multi-provider hub secret readiness (OSAC-4855)", func() {
		It("should not set StorageBackendReady=True when hub Secrets exist for only some dispatched providers", func() {
			name := "storage-test-partial-provider-secrets"
			createReadyTenantForStorage(ctx, name, testNamespace)
			// Create only an lvms-provider Secret with backend ID
			createHubSecretForBackend(ctx, name, "backend-lvms", "lvms", secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			configureTwoProviderReadinessClients(r, 0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse),
				"should not be True when only some providers have hub Secrets")
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))
			Expect(backendCond.Message).To(Equal("Hub Secret readiness by backend: ready (1): backend-lvms: lvms; not ready (1): backend-vast: vast; no storage backend registered"))
			Expect(tenant.Status.StorageBackends).To(ConsistOf(
				v1alpha1.StorageBackendStatus{
					Name:     "backend-lvms",
					Provider: "lvms",
					Ready:    true,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", "backend-lvms", "lvms", name),
				},
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast",
					Provider: "vast",
					Ready:    false,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) not found", "backend-vast", "vast", name),
				},
			))
		})

		It("should explicitly report when no backend Hub Secrets are ready", func() {
			name := "storage-test-no-provider-secrets"
			createReadyTenantForStorage(ctx, name, testNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			configureTwoProviderReadinessClients(r, 0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))
			Expect(backendCond.Message).To(Equal("Hub Secret readiness by backend: ready (0): none; not ready (2): backend-lvms: lvms, backend-vast: vast; no backend Hub Secrets are ready; no storage backend registered"))
			Expect(tenant.Status.StorageBackends).To(ConsistOf(
				v1alpha1.StorageBackendStatus{
					Name:     "backend-lvms",
					Provider: "lvms",
					Ready:    false,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) not found", "backend-lvms", "lvms", name),
				},
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast",
					Provider: "vast",
					Ready:    false,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) not found", "backend-vast", "vast", name),
				},
			))
		})

		It("should set StorageBackendReady=True when hub Secrets exist for all dispatched providers", func() {
			name := "storage-test-all-provider-secrets"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecretForBackend(ctx, name, "backend-lvms", "lvms", secretsNamespace)
			createHubSecretForBackend(ctx, name, "backend-vast", "vast", secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			configureTwoProviderReadinessClients(r, 0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue),
				"should be True when all providers have hub Secrets")
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
			Expect(backendCond.Message).To(Equal("Hub Secret readiness by backend: ready (2): backend-lvms: lvms, backend-vast: vast; not ready (0): none"))
			Expect(tenant.Status.StorageBackends).To(ConsistOf(
				v1alpha1.StorageBackendStatus{
					Name:     "backend-lvms",
					Provider: "lvms",
					Ready:    true,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", "backend-lvms", "lvms", name),
				},
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast",
					Provider: "vast",
					Ready:    true,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", "backend-vast", "vast", name),
				},
			))
		})

		It("should fall back to any-secret check when no tier definitions are available", func() {
			name := "storage-test-no-tiers-fallback"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			// No TiersClient/BackendsClient: tierDefinitions will be nil

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue),
				"should be True when any hub Secret exists and no tier definitions are available (backward compat)")
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
			Expect(backendCond.Message).To(Equal("No storage backend entries are available to evaluate (ready: 0; not ready: 0); legacy tenant-wide Hub Secret check: found a Secret"))
		})

		It("marks only the backend that owns the Secret Ready when both use one provider", func() {
			name := "storage-test-same-provider-backends"
			createReadyTenantForStorage(ctx, name, testNamespace)
			// Create Secret for only backend-vast-1, not backend-vast-2
			createHubSecretForBackend(ctx, name, "backend-vast-1", "vast", secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			configureTwoVastBackendsReadinessClients(r, 0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse),
				"should not be True when only one of two same-provider backends has its Secret")
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))
			Expect(tenant.Status.StorageBackends).To(ConsistOf(
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast-1",
					Provider: "vast",
					Ready:    true,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", "backend-vast-1", "vast", name),
				},
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast-2",
					Provider: "vast",
					Ready:    false,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) not found", "backend-vast-2", "vast", name),
				},
			))
		})

		It("reports all backend IDs Ready once each has its own Secret", func() {
			name := "storage-test-all-same-provider-secrets"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecretForBackend(ctx, name, "backend-vast-1", "vast", secretsNamespace)
			createHubSecretForBackend(ctx, name, "backend-vast-2", "vast", secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			configureTwoVastBackendsReadinessClients(r, 0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue),
				"should be True when both same-provider backends have their Secrets")
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
			Expect(tenant.Status.StorageBackends).To(ConsistOf(
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast-1",
					Provider: "vast",
					Ready:    true,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", "backend-vast-1", "vast", name),
				},
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast-2",
					Provider: "vast",
					Ready:    true,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", "backend-vast-2", "vast", name),
				},
			))
		})

		It("ignores a Secret carrying this backend ID but another tenant's label", func() {
			name := "storage-test-cross-tenant-isolation"
			otherTenant := "other-tenant"
			createReadyTenantForStorage(ctx, name, testNamespace)

			// Create a Secret with the correct backend ID but a different tenant label
			crossTenantSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("vast-tenant-config-%s-backend-vast-1", otherTenant),
					Namespace: secretsNamespace,
					Labels: map[string]string{
						osacTenantKey:             otherTenant, // different tenant!
						osacStorageProviderLabel:  "vast",
						osacStorageBackendIDLabel: "backend-vast-1",
					},
				},
				StringData: map[string]string{"provider": "vast"},
			}
			Expect(k8sClient.Create(ctx, crossTenantSecret)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, crossTenantSecret))).To(Succeed())
			})

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			configureTwoVastBackendsReadinessClients(r, 0)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse),
				"should not be True when a cross-tenant Secret exists")
			Expect(tenant.Status.StorageBackends).To(ConsistOf(
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast-1",
					Provider: "vast",
					Ready:    false,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) not found", "backend-vast-1", "vast", name),
				},
				v1alpha1.StorageBackendStatus{
					Name:     "backend-vast-2",
					Provider: "vast",
					Ready:    false,
					Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) not found", "backend-vast-2", "vast", name),
				},
			))
		})
	})

	Context("Multi-tier retry (OSAC-4855)", func() {
		It("should trigger retry when some tiers resolve but others are missing and provider is configured", func() {
			name := "storage-test-partial-tier-retry"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-local-sc", name, "local")
			// No SC for "block" tier

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("local", "backend-lvms"),
							newTestStorageTier("block", "backend-vast"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-lvms":
						return newTestStorageBackendGetResponse("lvms"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval), "should requeue for provisioning retry")

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse),
				"should be False when tiers are missing; handleCaaSDelete runs before this check so finalizer removal is safe (OSAC-4855)")
			Expect(clusterCond.Message).To(ContainSubstring(`tier "block" has no StorageClass`))

			// Resolved tier should still be present in status
			Expect(tenant.Status.StorageClasses).To(HaveLen(1))
			Expect(tenant.Status.StorageClasses[0].Tier).To(Equal("local"))

			Expect(tenant.Status.ClusterStorage).To(HaveLen(1))
			Expect(tenant.Status.ClusterStorage[0].ClusterName).To(Equal(string(mcmanager.LocalCluster)))
			Expect(tenant.Status.ClusterStorage[0].Ready).To(BeFalse())
			Expect(tenant.Status.ClusterStorage[0].Reason).To(Equal(v1alpha1.TenantReasonNotFound))

			// Provisioning job should be triggered for missing tiers
			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(1))

			By("triggering a new ClusterStorageProvider job via DesiredConfigVersion when a new OSAC tier is added after an initial job succeeded")
			r.Client = k8sClient
			tenant.Status.ClusterStorageJobs[0].State = v1alpha1.JobStateSucceeded
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			createLabeledStorageClass(ctx, name+"-block-sc", name, "block")
			waitForStorageClassInCache(name + "-block-sc")
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("local", "backend-lvms"),
							newTestStorageTier("block", "backend-vast"),
							newTestStorageTier("archive", "backend-vast"),
						},
					}.Build(), nil
				},
			}

			result, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(2),
				"DesiredConfigVersion change from new tier must trigger a fresh provision job instead of skipping")
		})

		It("should retry the failed job when the hub Secret appears", func() {
			name := "storage-test-failed-tier-retry"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecretForBackend(ctx, name, "backend-lvms", "lvms", secretsNamespace)
			createLabeledStorageClass(ctx, name+"-local-sc", name, "local")
			waitForStorageClassInCache(name + "-local-sc")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			tenant.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
				JobID:     "failed-cluster-storage",
				Type:      v1alpha1.JobTypeProvision,
				State:     v1alpha1.JobStateFailed,
				Timestamp: metav1.Now(),
			}}
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			triggers := 0
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-storage-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					triggers++
					return &provisioning.ProvisionResult{
						JobID:        "replacement-cluster-storage",
						InitialState: v1alpha1.JobStateRunning,
					}, nil
				},
				getProvisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					return provisioning.ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateRunning}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval, provisioning.DefaultMaxJobHistory,
			)
			// Use direct reads to make successive reconciles independent of cache lag.
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("local", "backend-lvms"),
							newTestStorageTier("block", "backend-vast"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-lvms":
						return newTestStorageBackendGetResponse("lvms"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			}

			// The failed job cannot be retried while the vast backend is absent.
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			Expect(triggers).To(BeZero())

			vastSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-vast",
				Namespace: secretsNamespace,
				Labels: map[string]string{
					osacTenantKey:             name,
					osacStorageProviderLabel:  "vast",
					osacStorageBackendIDLabel: "backend-vast",
				},
			}}
			Expect(k8sClient.Create(ctx, vastSecret)).To(Succeed())
			waitForIndexedClientObject(vastSecret)
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, vastSecret))).To(Succeed())
			})

			// Backend readiness enables the retry: failed job + hubSecretReady →
			// the lifecycle relaunches the job (a failed job is retried with
			// backoff once the backend that failed it is provisioned).
			result, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(triggers).To(Equal(1), "the failed job must be retried once the hub Secret appears")
			Expect(result.RequeueAfter).To(BeNumerically(">", 0), "the retry is followed by status polling")
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady).Status).To(Equal(metav1.ConditionFalse),
				"should be False when tiers are still missing")

			// Once the missing StorageClass appears, the condition flips to True
			// without needing another provisioning job.
			createLabeledStorageClass(ctx, name+"-block-sc", name, "block")
			waitForStorageClassInCache(name + "-block-sc")
			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.Status.StorageClasses).To(HaveLen(2))
			Expect(triggers).To(Equal(1), "only the single retry ran")
		})

		It("should set ClusterStorageReady=True when all defined tiers have StorageClasses and provider is configured", func() {
			name := "storage-test-all-tiers-resolved"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-local-sc", name, "local")
			createLabeledStorageClass(ctx, name+"-block-sc", name, "block")

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("local", "backend-lvms"),
							newTestStorageTier("block", "backend-vast"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-lvms":
						return newTestStorageBackendGetResponse("lvms"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue),
				"should be True when all defined tiers have StorageClasses")

			Expect(tenant.Status.StorageClasses).To(HaveLen(2))
			Expect(tenant.Status.ClusterStorageJobs).To(BeEmpty(),
				"no provisioning job should be triggered when all tiers are resolved")
		})

		It("should not trigger retry when no tier definitions are available and some SCs exist", func() {
			name := "storage-test-no-tiers-no-retry"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-default-sc", name, "default")

			clusterProvider := &mockProvisioningProvider{name: "cluster-storage-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			// No TiersClient/BackendsClient: tierDefinitions will be nil (backward compat)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue),
				"should be True when SCs exist and no tier definitions (backward compat)")

			Expect(tenant.Status.ClusterStorageJobs).To(BeEmpty())
		})
	})

	Context("Deprovisioning ordering", func() {
		It("should clean up cluster storage before backend teardown", func() {
			name := "storage-test-deprov-order"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			var deprovisionOrder []string
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovisionOrder = append(deprovisionOrder, "cluster-storage")
					return &provisioning.DeprovisionResult{
						Action: provisioning.DeprovisionTriggered,
						JobID:  "deprov-cs-1",
					}, nil
				},
				getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, _ string) (provisioning.ProvisionStatus, error) {
					return provisioning.ProvisionStatus{State: v1alpha1.JobStateSucceeded, Message: "done"}, nil
				},
			}
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerDeprovisionFunc: func(_ context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovisionOrder = append(deprovisionOrder, "backend")
					return &provisioning.DeprovisionResult{
						Action: provisioning.DeprovisionTriggered,
						JobID:  "deprov-be-1",
					}, nil
				},
				getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, _ string) (provisioning.ProvisionStatus, error) {
					return provisioning.ProvisionStatus{State: v1alpha1.JobStateSucceeded, Message: "done"}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(deprovisionOrder).To(HaveLen(2))
			}, 5*time.Second, 100*time.Millisecond).Should(Succeed())

			Expect(deprovisionOrder[0]).To(Equal("cluster-storage"))
			Expect(deprovisionOrder[1]).To(Equal("backend"))
		})
	})

	Context("Duplicate StorageClass detection", func() {
		It("should set ClusterStorageReady=False with MultipleFound when duplicate SCs exist for same tier", func() {
			name := "storage-test-dup-sc"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)
			createLabeledStorageClass(ctx, name+"-sc-1", name, "default")
			createLabeledStorageClass(ctx, name+"-sc-2", name, "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.TenantReasonMultipleFound))
			Expect(tenant.Status.StorageClasses).To(BeEmpty())
		})
	})

	Context("CaaS: mapClusterOrderToTenant", func() {
		It("should return reconcile request for the owning Tenant", func() {
			tenantName := "caas-map-valid"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)

			co := newClusterOrder("caas-map-co-1", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			requests := r.mapClusterOrderToTenant(ctx, co)
			Expect(requests).To(HaveLen(1))
			Expect(requests[0].Name).To(Equal(tenantName))
			Expect(requests[0].Namespace).To(Equal(testNamespace))
		})

		It("should return nil when tenant annotation is missing", func() {
			co := newClusterOrder("caas-map-no-annotation", testNamespace, nil)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			requests := r.mapClusterOrderToTenant(ctx, co)
			Expect(requests).To(BeNil())
		})

		It("should return nil when tenant annotation is empty", func() {
			co := newClusterOrder("caas-map-empty-annotation", testNamespace, map[string]string{
				osacTenantKey: "",
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			requests := r.mapClusterOrderToTenant(ctx, co)
			Expect(requests).To(BeNil())
		})

		It("should return nil when referenced Tenant does not exist", func() {
			co := newClusterOrder("caas-map-no-tenant", testNamespace, map[string]string{
				osacTenantKey: "nonexistent-tenant",
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			requests := r.mapClusterOrderToTenant(ctx, co)
			Expect(requests).To(BeNil())
		})
	})

	Context("Backend API routing (OSAC-1957)", func() {
		It("should fall through to SC resolution when BackendsClient is nil", func() {
			name := "storage-test-nil-client"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-sc", name, "default")

			// BackendProvider set but BackendsClient nil: should behave as no backend registered
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				&mockProvisioningProvider{}, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))
			Expect(backendCond.Message).To(Equal("No storage backend entries are available to evaluate (ready: 0; not ready: 0); legacy tenant-wide Hub Secret check: no Secret found; no fulfillment service connection configured; storage backend status unknown"))
			// Falls through to Stage 2: tenant-specific SC resolved, no AAP job triggered
			Expect(tenant.Status.StorageClasses).NotTo(BeEmpty())
			Expect(tenant.Status.StorageBackendJobs).To(BeEmpty())
		})

		It("should fall through to SC resolution when BackendsClient reports no backends (total=0)", func() {
			name := "storage-test-zero-backends"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, name+"-sc", name, "default")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				&mockProvisioningProvider{}, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.BackendsClient = &mockStorageBackendsClient{} // default: total=0

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))
			Expect(backendCond.Message).To(Equal("No storage backend entries are available to evaluate (ready: 0; not ready: 0); legacy tenant-wide Hub Secret check: no Secret found; no storage backend registered"))
			Expect(tenant.Status.StorageClasses).NotTo(BeEmpty())
			Expect(tenant.Status.StorageBackendJobs).To(BeEmpty())
		})

		It("should set BackendConfiguredNoProvider when backend is registered but no AAP configured", func() {
			name := "storage-test-backend-no-aap"
			createReadyTenantForStorage(ctx, name, testNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.BackendsClient = registeredBackendsClient(1)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.TenantReasonBackendConfiguredNoProvider))
			Expect(cond.Message).To(Equal("No storage backend entries are available to evaluate (ready: 0; not ready: 0); legacy tenant-wide Hub Secret check: no Secret found; storage backend is registered but no AAP is configured to provision the hub Secret for tenant \"storage-test-backend-no-aap\""))
			Expect(tenant.Status.StorageBackendJobs).To(BeEmpty())
		})

		It("should stay on the reconcile loop when cluster storage job failed and hub Secret exists", func() {
			name := "storage-test-cs-retry"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecret(ctx, name, secretsNamespace)

			// Mock returns an immediately-failed job so the second reconcile hits the retry path.
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerProvisionFunc: func(_ context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					return &provisioning.ProvisionResult{
						JobID:        "cs-job-retry",
						InitialState: v1alpha1.JobStateFailed,
						Message:      "cluster storage provisioning failed",
					}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			// First reconcile: triggers provisioning; mock returns immediately-failed job.
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// Second reconcile: failed job found, hub Secret exists → the
			// lifecycle keeps the tenant on the reconcile loop with a
			// backoff-paced requeue; once the backoff window elapses the
			// job is retried (the failed job no longer blocks the relaunch).
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0),
				"a failed job with a ready backend must stay on the reconcile loop")
		})

		It("should propagate error when BackendsClient.List returns a gRPC error", func() {
			name := "storage-test-backends-err"
			createReadyTenantForStorage(ctx, name, testNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				&mockProvisioningProvider{}, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: func(_ context.Context, _ *privatev1.StorageBackendsListRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
					return nil, fmt.Errorf("connection refused")
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("connection refused"))
		})

		It("should not requeue when cluster storage job failed and no hub Secret exists", func() {
			name := "storage-test-cs-no-retry"
			createReadyTenantForStorage(ctx, name, testNamespace)
			// No hub secret: hubSecretReady=false → wait for external trigger on failure.

			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerProvisionFunc: func(_ context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					return &provisioning.ProvisionResult{
						JobID:        "cs-job-no-retry",
						InitialState: v1alpha1.JobStateFailed,
						Message:      "cluster storage provisioning failed",
					}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			// First reconcile: triggers provisioning; mock returns immediately-failed job.
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// Second reconcile: failed job found, no hub Secret → no requeue (wait for external trigger).
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
		})
	})

	Context("CaaS: getClusterKubeconfig", func() {
		// HyperShift convention: HCP namespace = {HC-namespace}-{HC-name}
		const hcNamespace = "clusters-caas-test"
		const hcName = "test-hcp"
		const hcpNamespace = hcNamespace + "-" + hcName

		BeforeEach(func() {
			for _, nsName := range []string{hcNamespace, hcpNamespace} {
				ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}}
				if err := k8sClient.Create(ctx, ns); err != nil {
					Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
				}
			}
		})

		It("should return kubeconfig from HostedControlPlane Secret reference", func() {
			kubeconfigData := []byte("apiVersion: v1\nclusters: []\n")

			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "admin-kubeconfig",
					Namespace: hcpNamespace,
				},
				Data: map[string][]byte{
					"kubeconfig": kubeconfigData,
				},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, secret) })

			hcp := &hypershiftv1beta1.HostedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      hcName,
					Namespace: hcpNamespace,
				},
			}
			Expect(k8sClient.Create(ctx, hcp)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, hcp) })

			hcp.Status.KubeConfig = &hypershiftv1beta1.KubeconfigSecretRef{
				Name: "admin-kubeconfig",
				Key:  "kubeconfig",
			}
			Expect(k8sClient.Status().Update(ctx, hcp)).To(Succeed())

			co := newClusterOrder("caas-kc-valid", testNamespace, nil)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })
			co.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: hcName,
			}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			result, err := r.getClusterKubeconfig(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(kubeconfigData))
		})

		It("should return nil when ClusterReference is nil", func() {
			co := newClusterOrder("caas-kc-no-ref", testNamespace, nil)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			result, err := r.getClusterKubeconfig(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(BeNil())
		})

		It("should return nil when HostedControlPlane does not exist", func() {
			co := newClusterOrder("caas-kc-no-hcp", testNamespace, nil)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })
			co.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: "nonexistent-hcp",
			}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			result, err := r.getClusterKubeconfig(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(BeNil())
		})

		It("should return nil when kubeconfig Secret does not exist", func() {
			hcpNsNoSecret := hcNamespace + "-test-hcp-no-secret"
			nsNoSecret := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: hcpNsNoSecret}}
			if err := k8sClient.Create(ctx, nsNoSecret); err != nil {
				Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
			}

			hcp := &hypershiftv1beta1.HostedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-hcp-no-secret",
					Namespace: hcpNsNoSecret,
				},
			}
			Expect(k8sClient.Create(ctx, hcp)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, hcp) })

			hcp.Status.KubeConfig = &hypershiftv1beta1.KubeconfigSecretRef{
				Name: "nonexistent-secret",
				Key:  "kubeconfig",
			}
			Expect(k8sClient.Status().Update(ctx, hcp)).To(Succeed())

			co := newClusterOrder("caas-kc-no-secret", testNamespace, nil)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })
			co.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: "test-hcp-no-secret",
			}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			result, err := r.getClusterKubeconfig(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(BeNil())
		})
	})

	Context("CaaS: provisioning trigger", func() {
		deleteClusterOrderForTest := func(co *v1alpha1.ClusterOrder) {
			current := &v1alpha1.ClusterOrder{}
			key := client.ObjectKeyFromObject(co)
			if err := k8sClient.Get(ctx, key, current); err != nil {
				Expect(client.IgnoreNotFound(err)).To(Succeed())
				return
			}
			if controllerutil.RemoveFinalizer(current, clusterStorageFinalizer) {
				Expect(k8sClient.Update(ctx, current)).To(Succeed())
			}
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, current))).To(Succeed())
			Eventually(func(g Gomega) {
				remaining := &v1alpha1.ClusterOrder{}
				err := k8sClient.Get(ctx, key, remaining)
				g.Expect(err).To(HaveOccurred())
				g.Expect(client.IgnoreNotFound(err)).To(Succeed())
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
		}

		// createReadyClusterOrderFor creates a Ready ClusterOrder owned by the
		// tenant and waits until the cached client sees it as Ready, because
		// handleCaaSUpdate lists ClusterOrders through the cache.
		createReadyClusterOrderFor := func(tenantName, coName string) *v1alpha1.ClusterOrder {
			co := newClusterOrder(coName, testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { deleteClusterOrderForTest(co) })

			co.Status.Phase = v1alpha1.ClusterOrderPhaseReady
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			Eventually(func(g Gomega) {
				cached := &v1alpha1.ClusterOrder{}
				g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(co), cached)).To(Succeed())
				g.Expect(cached.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseReady))
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
			return co
		}

		const caasTierBackendID = "backend-caas"

		// newCaaSReconciler builds a reconciler with both providers set.
		newCaaSReconciler := func(clusterProvider *mockProvisioningProvider) *StorageReconciler {
			return NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				&mockProvisioningProvider{}, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
		}

		// newCaaSTierReconciler builds a CaaS reconciler whose tier catalog
		// resolves one OSAC-managed tier ("default") backed by one registered
		// backend, so the CaaS stage may run without a VMaaS StorageClass.
		newCaaSTierReconciler := func(clusterProvider *mockProvisioningProvider) *StorageReconciler {
			r := newCaaSReconciler(clusterProvider)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("default", caasTierBackendID)},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: registeredBackendsClient(1).listFunc,
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					// ceph, not lvms: lvms-backed tiers are excluded from the
					// CaaS target and would never dispatch here.
					return newTestStorageBackendGetResponse("ceph"), nil
				},
			}
			return r
		}

		// createCaaSTierHubSecret creates the per-backend hub Secret that makes
		// hubSecretReady true for the tier catalog in newCaaSTierReconciler.
		createCaaSTierHubSecret := func(tenantName string) {
			createHubSecretForBackend(ctx, tenantName, caasTierBackendID, "ceph", secretsNamespace)
		}

		// createCaaSKubeconfig gives the ClusterOrder a ClusterReference, a
		// HostedControlPlane and its admin-kubeconfig Secret so that
		// getClusterKubeconfig returns bytes. It waits until the cached client
		// sees all three.
		var createCaaSKubeconfigWithData func(co *v1alpha1.ClusterOrder, suffix string, kubeconfig []byte)
		createCaaSKubeconfig := func(co *v1alpha1.ClusterOrder, suffix string) {
			createCaaSKubeconfigWithData(co, suffix, []byte("apiVersion: v1\nclusters: []\n"))
		}
		createCaaSKubeconfigWithData = func(co *v1alpha1.ClusterOrder, suffix string, kubeconfig []byte) {
			hcNamespace := "clusters-" + suffix
			hcName := "hcp-" + suffix
			hcpNamespace := hcNamespace + "-" + hcName

			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: hcpNamespace}}
			if err := k8sClient.Create(ctx, ns); err != nil {
				Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
			}

			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "admin-kubeconfig", Namespace: hcpNamespace},
				Data:       map[string][]byte{"kubeconfig": kubeconfig},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secret))).To(Succeed())
			})

			hcp := &hypershiftv1beta1.HostedControlPlane{
				ObjectMeta: metav1.ObjectMeta{Name: hcName, Namespace: hcpNamespace},
			}
			Expect(k8sClient.Create(ctx, hcp)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, hcp))).To(Succeed())
			})
			hcp.Status.KubeConfig = &hypershiftv1beta1.KubeconfigSecretRef{
				Name: "admin-kubeconfig",
				Key:  "kubeconfig",
			}
			Expect(k8sClient.Status().Update(ctx, hcp)).To(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
			co.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: hcName,
			}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			Eventually(func(g Gomega) {
				cachedHCP := &hypershiftv1beta1.HostedControlPlane{}
				g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(hcp), cachedHCP)).To(Succeed())
				g.Expect(cachedHCP.Status.KubeConfig).NotTo(BeNil())
				cachedSecret := &corev1.Secret{}
				g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(secret), cachedSecret)).To(Succeed())
				cachedCO := &v1alpha1.ClusterOrder{}
				g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(co), cachedCO)).To(Succeed())
				g.Expect(cachedCO.Status.ClusterReference).NotTo(BeNil())
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
		}

		// waitForCachedStorageObjects waits until the cached client returns the
		// latest ClusterOrder and Tenant. Reconcile reads both from the cache, so
		// a second reconcile on a stale Tenant would fail its status update with
		// a conflict.
		waitForCachedStorageObjects := func(co *v1alpha1.ClusterOrder, tenant types.NamespacedName) {
			Eventually(func(g Gomega) {
				for _, pair := range []struct {
					key            client.ObjectKey
					cached, latest client.Object
				}{
					{client.ObjectKeyFromObject(co), &v1alpha1.ClusterOrder{}, &v1alpha1.ClusterOrder{}},
					{tenant, &v1alpha1.Tenant{}, &v1alpha1.Tenant{}},
				} {
					g.Expect(k8sClient.Get(ctx, pair.key, pair.latest)).To(Succeed())
					g.Expect(indexedClient.Get(ctx, pair.key, pair.cached)).To(Succeed())
					g.Expect(pair.cached.GetResourceVersion()).To(Equal(pair.latest.GetResourceVersion()))
				}
			}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
		}

		// envtestGuestKubeconfig returns a kubeconfig for the envtest API
		// server, so StorageClass discovery on the "guest" cluster reads the
		// StorageClasses created by the test.
		envtestGuestKubeconfig := func() []byte {
			config := clientcmdapi.NewConfig()
			config.Clusters["guest"] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
			config.AuthInfos["admin"] = &clientcmdapi.AuthInfo{
				ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData, Token: cfg.BearerToken,
			}
			config.Contexts["guest"] = &clientcmdapi.Context{Cluster: "guest", AuthInfo: "admin"}
			config.CurrentContext = "guest"
			data, err := clientcmd.Write(*config)
			Expect(err).NotTo(HaveOccurred())
			return data
		}

		// expectCaaSNotTriggered asserts the CaaS stage left the ClusterOrder
		// untouched: no storage finalizer and no ClusterStorageReady condition.
		expectCaaSNotTriggered := func(co *v1alpha1.ClusterOrder) {
			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).NotTo(ContainElement(clusterStorageFinalizer))
			Expect(updatedCO.Status.Conditions).NotTo(ContainElement(HaveField("Type",
				string(v1alpha1.ClusterOrderConditionClusterStorageReady))))
		}

		// expectCaaSTriggered asserts the CaaS stage processed the ClusterOrder:
		// it has the storage finalizer and ClusterStorageReady is False.
		expectCaaSTriggered := func(co *v1alpha1.ClusterOrder) {
			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).To(ContainElement(clusterStorageFinalizer))
			Expect(updatedCO.IsStatusConditionFalse(
				string(v1alpha1.ClusterOrderConditionClusterStorageReady))).To(BeTrue())
		}

		It("should run CaaS cleanup for resolved endpoint-only VAST NFS without backend connections", func() {
			tenantName := "caas-vast-nfs-cleanup"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-vast-nfs-cleanup-co")
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Update(ctx, co)).To(Succeed())
			createCaaSKubeconfig(co, "nfs-cleanup")

			var gotTiers []provisioning.TierDefinition
			var gotConnections map[string]provisioning.BackendConnection
			provider := &mockProvisioningProvider{
				name: "caas-mock",
				triggerDeprovisionFunc: func(dctx context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					gotTiers = provisioning.StorageTierDefinitionsFromContext(dctx)
					gotConnections = provisioning.StorageBackendConnectionsFromContext(dctx)
					return &provisioning.DeprovisionResult{
						Action:                 provisioning.DeprovisionTriggered,
						JobID:                  "caas-vast-nfs-cleanup",
						BlockDeletionOnFailure: true,
					}, nil
				},
			}
			r := newCaaSReconciler(provider)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					tier := newTestStorageTier("gold", "backend-vast")
					return privatev1.StorageTiersListResponse_builder{Items: []*privatev1.StorageTier{tier}}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return privatev1.StorageBackendsGetResponse_builder{
						Object: endpointOnlyVASTBackend("backend-vast", "vast-east"),
					}.Build(), nil
				},
			}

			resolvedCtx, tiers, _, skipped, err := resolveAndPartitionTierContext(
				ctx, r.TiersClient, r.BackendsClient, nil, "tenant", tenantName,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(BeFalse())
			Expect(tiers).To(ConsistOf(provisioning.TierDefinition{
				Name: "gold", Protocol: "nfs", Provider: "vast", BackendID: "backend-vast",
				QosLimits: provisioning.TierQosLimits{
					MaxReadBandwidthMBs: 100, MaxWriteBandwidthMBs: 100,
				},
			}))
			Expect(provisioning.StorageBackendConnectionsFromContext(resolvedCtx)).To(BeEmpty())

			result, err := r.handleCaaSDelete(resolvedCtx, &v1alpha1.Tenant{
				ObjectMeta: metav1.ObjectMeta{Name: tenantName},
			}, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(gotTiers).To(HaveLen(1), "the delete job must receive the resolved tier even without backend credentials")
			Expect(gotConnections).To(BeEmpty())
		})

		// The periodic catalog poller fills the shared snapshot, and Tenant
		// reconciles then resolve tiers from it rather than from the services.
		It("should run CaaS cleanup for endpoint-only VAST NFS resolved from the cached catalog", func() {
			tenantName := "caas-vast-nfs-cached-cleanup"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-vast-nfs-cached-cleanup-co")
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Update(ctx, co)).To(Succeed())
			createCaaSKubeconfig(co, "nfs-cached-cleanup")

			var gotTiers []provisioning.TierDefinition
			provider := &mockProvisioningProvider{
				name: "caas-mock",
				triggerDeprovisionFunc: func(dctx context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					gotTiers = provisioning.StorageTierDefinitionsFromContext(dctx)
					return &provisioning.DeprovisionResult{
						Action:                 provisioning.DeprovisionTriggered,
						JobID:                  "caas-vast-nfs-cached-cleanup",
						BlockDeletionOnFailure: true,
					}, nil
				},
			}
			r := newCaaSReconciler(provider)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					tier := newTestStorageTier("gold", "backend-vast")
					return privatev1.StorageTiersListResponse_builder{Items: []*privatev1.StorageTier{tier}}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: registeredBackendsClient(1).listFunc,
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return privatev1.StorageBackendsGetResponse_builder{
						Object: endpointOnlyVASTBackend("backend-vast", "vast-east"),
					}.Build(), nil
				},
			}

			_, err := r.syncCatalog(ctx)
			Expect(err).NotTo(HaveOccurred())
			cachedCtx, tiers, _, skipped, err := r.resolveTenantTierContext(ctx, tenantName)
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(BeFalse())
			Expect(tiers).To(HaveLen(1))
			Expect(provisioning.StorageBackendConnectionsFromContext(cachedCtx)).To(BeEmpty())

			result, err := r.handleCaaSDelete(cachedCtx, &v1alpha1.Tenant{
				ObjectMeta: metav1.ObjectMeta{Name: tenantName},
			}, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(gotTiers).To(HaveLen(1),
				"a catalog resolved from the cached snapshot must still launch the delete job")
		})

		It("polls CaaS teardown without retrying a failed job until backend connections return", func() {
			tenantName := "caas-blocked-deprovision-no-connections"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-blocked-deprovision-no-connections-co")
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Update(ctx, co)).To(Succeed())
			co.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
				JobID:                  "blocking-deprovision",
				Type:                   v1alpha1.JobTypeDeprovision,
				State:                  v1alpha1.JobStateRunning,
				BlockDeletionOnFailure: true,
				Timestamp:              metav1.NewTime(time.Now().Add(-time.Hour)),
			}}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())
			createCaaSKubeconfig(co, "blocked-deprov")

			triggered := 0
			polled := 0
			jobState := v1alpha1.JobStateFailed
			provider := &mockProvisioningProvider{
				name: "caas-mock",
				getDeprovisionStatusFunc: func(context.Context, client.Object, string) (provisioning.ProvisionStatus, error) {
					polled++
					return provisioning.ProvisionStatus{State: jobState}, nil
				},
				triggerDeprovisionFunc: func(context.Context, client.Object, []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					triggered++
					return &provisioning.DeprovisionResult{
						Action:                 provisioning.DeprovisionTriggered,
						JobID:                  "replacement-deprovision",
						BlockDeletionOnFailure: true,
					}, nil
				},
			}
			r := newCaaSReconciler(provider)
			r.Client = k8sClient
			tenant := &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: tenantName}}
			result, err := r.handleCaaSDelete(ctx, tenant, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(polled).To(Equal(1))
			Expect(triggered).To(BeZero(), "a replacement job must not run without its backend inputs")

			updated := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updated)).To(Succeed())
			Expect(updated.Finalizers).To(ContainElement(clusterStorageFinalizer))
			Expect(updated.Status.ClusterStorageJobs).To(HaveLen(1))
			Expect(updated.Status.ClusterStorageJobs[0].JobID).To(Equal("blocking-deprovision"))
			Expect(updated.Status.ClusterStorageJobs[0].State).To(Equal(v1alpha1.JobStateFailed))

			result, err = r.handleCaaSDelete(ctx, tenant, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(polled).To(Equal(1))
			Expect(triggered).To(BeZero())

			restoredCtx := provisioning.WithStorageBackendConnections(ctx, map[string]provisioning.BackendConnection{
				"backend-vast": {Endpoint: "vast.example.com"},
			})
			result, err = r.handleCaaSDelete(restoredCtx, tenant, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(triggered).To(Equal(1))
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updated)).To(Succeed())
			replacement := provisioning.FindLatestJobByType(updated.Status.ClusterStorageJobs, v1alpha1.JobTypeDeprovision)
			Expect(replacement).NotTo(BeNil())
			Expect(replacement.JobID).To(Equal("replacement-deprovision"))

			jobState = v1alpha1.JobStateSucceeded
			result, err = r.handleCaaSDelete(ctx, tenant, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeZero())
			Expect(polled).To(Equal(2))
			Expect(triggered).To(Equal(1))
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updated)).To(Succeed())
			Expect(updated.Finalizers).NotTo(ContainElement(clusterStorageFinalizer))
		})

		It("does not add the storage finalizer when a refreshed ClusterOrder is already ready", func() {
			tenantName := "caas-finalizer-refresh-ready"
			co := createReadyClusterOrderFor(tenantName, "caas-finalizer-refresh-ready")
			listed := co.DeepCopy()
			co.SetStatusCondition(
				string(v1alpha1.ClusterOrderConditionClusterStorageReady),
				metav1.ConditionTrue,
				"StorageClasses are ready",
				v1alpha1.TenantReasonFound,
			)
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			r := newCaaSReconciler(&mockProvisioningProvider{name: "caas-mock"})
			r.Client = k8sClient
			r.APIReader = k8sClient
			process, err := r.ensureCaaSStorageFinalizer(ctx, listed, tenantName)
			Expect(err).NotTo(HaveOccurred())
			Expect(process).To(BeFalse(), "a stale listed object must not re-add a finalizer after storage became ready")

			current := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), current)).To(Succeed())
			Expect(current.Finalizers).NotTo(ContainElement(clusterStorageFinalizer))
		})

		isTenant := func(resource client.Object) bool {
			_, ok := resource.(*v1alpha1.Tenant)
			return ok
		}
		isClusterOrder := func(resource client.Object) bool {
			_, ok := resource.(*v1alpha1.ClusterOrder)
			return ok
		}

		// newRecordingProvider returns a cluster provider that records the
		// resource kinds it was asked to provision ("Tenant", "ClusterOrder")
		// and then delegates to the default mock.
		newRecordingProvider := func() (*mockProvisioningProvider, *[]string) {
			triggered := &[]string{}
			return &mockProvisioningProvider{
				name: "caas-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					switch resource.(type) {
					case *v1alpha1.Tenant:
						*triggered = append(*triggered, "Tenant")
					case *v1alpha1.ClusterOrder:
						*triggered = append(*triggered, "ClusterOrder")
					}
					return (&mockProvisioningProvider{}).TriggerProvision(ctx, resource)
				},
			}, triggered
		}

		// newFailingProvider returns a cluster provider whose provision trigger
		// fails with errMsg for resources matching failOn and delegates to the
		// default mock otherwise.
		newFailingProviderFor := func(errFor func(client.Object) error) *mockProvisioningProvider {
			return &mockProvisioningProvider{
				name: "caas-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					if err := errFor(resource); err != nil {
						return nil, err
					}
					return (&mockProvisioningProvider{}).TriggerProvision(ctx, resource)
				},
			}
		}
		newFailingProvider := func(failOn func(client.Object) bool, errMsg string) *mockProvisioningProvider {
			return newFailingProviderFor(func(resource client.Object) error {
				if failOn(resource) {
					return errors.New(errMsg)
				}
				return nil
			})
		}

		It("should pass a prepared endpoint-only VAST NFS tier to CaaS class setup without credentials", func() {
			tenantName := "caas-vast-nfs-class-contract"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-vast-nfs-class-contract-co")
			createCaaSKubeconfig(co, "vast-nfs-class-contract")

			tier := newTestStorageTier("gold", "backend-vast")
			tier.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
			var gotTiers []provisioning.TierDefinition
			var gotConnections map[string]provisioning.BackendConnection
			clusterProvider := &mockProvisioningProvider{
				name: "caas-mock",
				triggerProvisionFunc: func(pctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					if _, ok := resource.(*v1alpha1.ClusterOrder); !ok {
						return nil, fmt.Errorf("unexpected provisioning resource %T", resource)
					}
					gotTiers = provisioning.StorageTierDefinitionsFromContext(pctx)
					gotConnections = provisioning.StorageBackendConnectionsFromContext(pctx)
					return (&mockProvisioningProvider{}).TriggerProvision(pctx, resource)
				},
			}
			r := newCaaSReconciler(clusterProvider)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{Items: []*privatev1.StorageTier{tier}}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: registeredBackendsClient(1).listFunc,
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return privatev1.StorageBackendsGetResponse_builder{
						Object: endpointOnlyVASTBackend("backend-vast", "vast-east"),
					}.Build(), nil
				},
			}
			r.VASTNFSSecretsClient = &preparationTestSecrets{items: []*privatev1.Secret{{
				Id:       "vast-preparation",
				Metadata: privatev1.Metadata_builder{Tenant: "system", Name: tenantName + "--vast-east"}.Build(),
				Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}}}

			_, err := r.Reconcile(ctx, storageReconcileRequest(types.NamespacedName{Name: tenantName, Namespace: testNamespace}))
			Expect(err).NotTo(HaveOccurred())
			Expect(gotTiers).To(ConsistOf(provisioning.TierDefinition{
				Name: "gold", Protocol: "nfs", Provider: "vast", BackendID: "backend-vast",
				QosLimits: provisioning.TierQosLimits{
					MaxReadBandwidthMBs: 100, MaxWriteBandwidthMBs: 100,
				},
			}))
			Expect(gotConnections).NotTo(HaveKey("backend-vast"))
		})

		Context("tiers whose VAST NFS preparation is not ready at install", func() {
			type skipFixture struct {
				co       *v1alpha1.ClusterOrder
				r        *StorageReconciler
				secrets  *preparationTestSecrets
				nn       types.NamespacedName
				launches *[][]string
			}

			// newSkipFixture builds a tenant with a local tier ("default") and one
			// VAST NFS tier per entry of nfsBackends (tier name -> backend name),
			// each on its own endpoint-only VAST backend, and a Ready ClusterOrder
			// whose storage is not installed yet. envtest is also the guest, so
			// StorageClasses created by the test are what the job "installed".
			// lookupFails lists backend IDs whose lookup succeeds once, for the
			// tier catalog, and then fails, for the preparation. No preparation
			// exists at first.
			newSkipFixture := func(name string, withLocalTier bool, nfsBackends map[string]string, lookupFails ...string) skipFixture {
				createReadyTenantForStorage(ctx, name, testNamespace)
				co := createReadyClusterOrderFor(name, name+"-co")
				createCaaSKubeconfigWithData(co, name, envtestGuestKubeconfig())

				tiers := make([]*privatev1.StorageTier, 0, 1+len(nfsBackends))
				if withLocalTier {
					createCaaSTierHubSecret(name)
					tiers = append(tiers, newTestStorageTier("default", caasTierBackendID))
				}
				backends := map[string]*privatev1.StorageBackend{}
				for tierName, backendName := range nfsBackends {
					backendID := "backend-" + backendName
					tier := newTestStorageTier(tierName, backendID)
					tier.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
					tiers = append(tiers, tier)
					backends[backendID] = endpointOnlyVASTBackend(backendID, backendName)
				}

				launches := &[][]string{}
				provider := &mockProvisioningProvider{
					name: "caas-mock",
					triggerProvisionFunc: func(pctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
						if _, ok := resource.(*v1alpha1.ClusterOrder); ok {
							defs := provisioning.StorageTierDefinitionsFromContext(pctx)
							names := make([]string, 0, len(defs))
							for _, tier := range defs {
								names = append(names, tier.Name)
							}
							*launches = append(*launches, names)
						}
						return (&mockProvisioningProvider{}).TriggerProvision(pctx, resource)
					},
				}
				r := newCaaSReconciler(provider)
				r.TiersClient = &mockStorageTiersLister{
					listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
						return privatev1.StorageTiersListResponse_builder{Items: tiers}.Build(), nil
					},
				}
				lookups := map[string]int{}
				r.BackendsClient = &mockStorageBackendsClient{
					listFunc: registeredBackendsClient(int32(len(backends) + 1)).listFunc,
					getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
						lookups[in.GetId()]++
						if slices.Contains(lookupFails, in.GetId()) && lookups[in.GetId()] > 1 {
							return nil, status.Error(codes.Unavailable, "backend lookup unavailable")
						}
						if backend, ok := backends[in.GetId()]; ok {
							return privatev1.StorageBackendsGetResponse_builder{Object: backend}.Build(), nil
						}
						// ceph, not lvms: the "default" tier must stay eligible
						// for CaaS dispatch (lvms is excluded).
						return newTestStorageBackendGetResponse("ceph"), nil
					},
				}
				secrets := &preparationTestSecrets{}
				r.VASTNFSSecretsClient = secrets
				return skipFixture{
					co: co, r: r, secrets: secrets, launches: launches,
					nn: types.NamespacedName{Name: name, Namespace: testNamespace},
				}
			}

			prepare := func(f skipFixture, backendNames ...string) {
				for _, backendName := range backendNames {
					f.secrets.items = append(f.secrets.items, &privatev1.Secret{
						Id:       "preparation-" + backendName,
						Metadata: privatev1.Metadata_builder{Tenant: "system", Name: f.nn.Name + "--" + backendName}.Build(),
						Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
					})
				}
			}

			reconcile := func(f skipFixture) ctrl.Result {
				waitForCachedStorageObjects(f.co, f.nn)
				result, err := f.r.Reconcile(ctx, storageReconcileRequest(f.nn))
				Expect(err).NotTo(HaveOccurred())
				return result
			}

			// install runs the class job: the first reconcile launches it, the
			// test creates the StorageClasses the job would have created, and
			// the second reconcile sees the job succeed and discovers them.
			install := func(f skipFixture, installedTiers ...string) {
				reconcile(f)
				Expect(*f.launches).To(HaveLen(1))
				Expect((*f.launches)[0]).To(ConsistOf(installedTiers))
				for _, tier := range installedTiers {
					createLabeledStorageClass(ctx, f.nn.Name+"-"+tier, f.nn.Name, tier)
				}
				reconcile(f)
			}

			storageReady := func(f skipFixture) *metav1.Condition {
				current := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.co), current)).To(Succeed())
				return apimeta.FindStatusCondition(current.Status.Conditions,
					string(v1alpha1.ClusterOrderConditionClusterStorageReady))
			}

			tenantEntries := func(f skipFixture) []v1alpha1.ClusterStorageStatus {
				tenant := &v1alpha1.Tenant{}
				Expect(k8sClient.Get(ctx, f.nn, tenant)).To(Succeed())
				return tenant.Status.ClusterStorage
			}

			expectUnreadable := func(f skipFixture) {
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(tenantReasonVASTNFSPreparationNotReady))
				Expect(condition.Message).To(Equal("VAST NFS preparation could not be read, retrying"))
			}

			// newHoldFixture builds the state the NoReadyProvisionableTiers
			// hold guards: the only ready tier is lvms (excluded from the CaaS
			// target) while the gold tier waits for its VAST NFS
			// preparation, which this fixture withholds. The catalog's
			// provisionable tier list is non-empty, so the cluster must hold
			// instead of dispatching a job with an empty tier list.
			newHoldFixture := func(name string) skipFixture {
				createReadyTenantForStorage(ctx, name, testNamespace)
				co := createReadyClusterOrderFor(name, name+"-co")
				createCaaSKubeconfigWithData(co, name, envtestGuestKubeconfig())
				createCaaSTierHubSecret(name)

				gold := newTestStorageTier("gold", "backend-vast-east")
				gold.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
				tiers := []*privatev1.StorageTier{
					newTestStorageTier("default", caasTierBackendID),
					gold,
				}

				launches := &[][]string{}
				provider := &mockProvisioningProvider{
					name: "caas-mock",
					triggerProvisionFunc: func(pctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
						if _, ok := resource.(*v1alpha1.ClusterOrder); ok {
							defs := provisioning.StorageTierDefinitionsFromContext(pctx)
							names := make([]string, 0, len(defs))
							for _, tier := range defs {
								names = append(names, tier.Name)
							}
							*launches = append(*launches, names)
						}
						return (&mockProvisioningProvider{}).TriggerProvision(pctx, resource)
					},
					getProvisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
						// Keep the job non-terminal so a launching reconcile
						// returns with a requeue instead of running the
						// post-provision StorageClass discovery.
						return provisioning.ProvisionStatus{
							JobID:   jobID,
							State:   v1alpha1.JobStateRunning,
							Message: "running",
						}, nil
					},
				}
				r := newCaaSReconciler(provider)
				r.TiersClient = &mockStorageTiersLister{
					listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
						return privatev1.StorageTiersListResponse_builder{Items: tiers}.Build(), nil
					},
				}
				r.BackendsClient = &mockStorageBackendsClient{
					listFunc: registeredBackendsClient(2).listFunc,
					getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
						if in.GetId() == caasTierBackendID {
							// lvms, not ceph: this tier is ready today but
							// excluded from the CaaS target, so
							// without the hold it would mask an empty
							// dispatch list.
							return newTestStorageBackendGetResponse("lvms"), nil
						}
						return privatev1.StorageBackendsGetResponse_builder{
							Object: endpointOnlyVASTBackend("backend-vast-east", "vast-east"),
						}.Build(), nil
					},
				}
				secrets := &preparationTestSecrets{}
				r.VASTNFSSecretsClient = secrets
				return skipFixture{
					co: co, r: r, secrets: secrets, launches: launches,
					nn: types.NamespacedName{Name: name, Namespace: testNamespace},
				}
			}

			It("holds provisioning when every ready tier is CaaS-excluded and a provisionable tier waits", func() {
				f := newHoldFixture("caas-hold-no-ready-tiers")

				reconcile(f)

				Expect(*f.launches).To(BeEmpty(),
					"no job may be dispatched while the only ready tier is excluded from the CaaS target")
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(clusterStorageReasonNoReadyTiers))
				Expect(condition.Message).To(ContainSubstring("gold"),
					"the hold message names the tier the cluster waits for")
				current := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.co), current)).To(Succeed())
				Expect(current.Finalizers).NotTo(ContainElement(clusterStorageFinalizer),
					"a held cluster carries no storage finalizer yet")
				Expect(tenantEntries(f)).To(ContainElement(v1alpha1.ClusterStorageStatus{
					ClusterName: f.co.Name,
					Ready:       false,
					Reason:      clusterStorageReasonNoReadyTiers,
				}))

				// Once the withheld preparation appears the tier dispatches
				// and the held reason is cleared.
				prepare(f, "vast-east")
				reconcile(f)
				Expect(*f.launches).To(HaveLen(1))
				Expect((*f.launches)[0]).To(ConsistOf("gold"))
				condition = storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Reason).To(Equal(clusterStorageReasonProvisioning),
					"a released hold must not keep reporting the held reason")
			})

			It("keeps polling a running job while no provisionable tier is ready", func() {
				f := newHoldFixture("caas-hold-kept-job")

				// First reconcile holds: no ready provisionable tier.
				reconcile(f)
				Expect(*f.launches).To(BeEmpty())

				// A job launched earlier (before the local tier turned lvms or
				// while gold was ready) is kept: the hold must not replace its
				// polling.
				polled := 0
				f.r.ClusterStorageProvider.(*mockProvisioningProvider).getProvisionStatusFunc =
					func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
						polled++
						return provisioning.ProvisionStatus{
							JobID:   jobID,
							State:   v1alpha1.JobStateRunning,
							Message: "running",
						}, nil
					}
				current := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.co), current)).To(Succeed())
				current.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
					JobID:     "running-job",
					Type:      v1alpha1.JobTypeProvision,
					State:     v1alpha1.JobStateRunning,
					Timestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
				}}
				Expect(k8sClient.Status().Update(ctx, current)).To(Succeed())
				waitForCachedStorageObjects(current, f.nn)

				reconcile(f)

				Expect(*f.launches).To(BeEmpty(), "a kept job is polled, never relaunched")
				Expect(polled).NotTo(BeZero(), "the running job must still be polled")
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Reason).To(Equal(clusterStorageReasonProvisioning),
					"the held reason is replaced once the kept job is followed")
			})

			It("installs the ready tiers and names the skipped one on the ClusterOrder", func() {
				f := newSkipFixture("caas-skip-one-of-two", true,
					map[string]string{"gold": "vast-east", "silver": "vast-west"})
				prepare(f, "vast-east")

				install(f, "default", "gold")
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
				Expect(condition.Message).To(ContainSubstring(`skipped: "silver"`))
			})

			It("discovers pared-down CLaaS StorageClasses with managed-by label and osac.tier parameter", func() {
				f := newSkipFixture("caas-pared-down-sc", false,
					map[string]string{"gold": "vast-east"})
				prepare(f, "vast-east")

				reconcile(f)
				Expect(*f.launches).To(HaveLen(1))
				Expect((*f.launches)[0]).To(ConsistOf("gold"))

				sc := &storagev1.StorageClass{
					ObjectMeta: metav1.ObjectMeta{
						Name: "osac-caas-pared-down-sc-gold",
						Labels: map[string]string{
							osacManagedByLabel: osacCSIDriverManagedByValue,
						},
					},
					Provisioner: "csi.osac.openshift.io",
					Parameters: map[string]string{
						osacCSITierParameter: "gold",
					},
				}
				Expect(k8sClient.Create(ctx, sc)).To(Succeed())
				waitForIndexedClientObject(sc)
				DeferCleanup(func() {
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, sc))).To(Succeed())
				})

				reconcile(f)
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
			})

			It("installs a tenant's other tiers when it has no VAST NFS preparation", func() {
				f := newSkipFixture("caas-skip-no-secret", true, map[string]string{"gold": "vast-east"})

				install(f, "default")
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
				Expect(condition.Message).To(ContainSubstring(`skipped: "gold"`))
				Expect(condition.Message).NotTo(ContainSubstring("SecretsService"))
			})

			It("judges a completed install by its launched tiers when a preparation vanishes mid-job", func() {
				f := newSkipFixture("caas-launched-midjob", true, map[string]string{"gold": "vast-east"})
				prepare(f, "vast-east")

				reconcile(f)
				Expect(*f.launches).To(HaveLen(1))
				Expect((*f.launches)[0]).To(ConsistOf("default", "gold"))

				// The preparation disappears while the job runs. The launched
				// gold tier must stay expected — tiers apply only at install,
				// so the class the job created cannot be replaced by a
				// relaunch.
				f.secrets.items = nil

				for _, tier := range []string{"default", "gold"} {
					createLabeledStorageClass(ctx, f.nn.Name+"-"+tier, f.nn.Name, tier)
				}
				reconcile(f)

				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
			})

			It("counts no StorageClass when the job launched only CaaS-excluded tiers", func() {
				f := newHoldFixture("caas-lvms-only-record")
				f.r.ClusterStorageProvider.(*mockProvisioningProvider).getProvisionStatusFunc =
					func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
						return provisioning.ProvisionStatus{
							JobID:   jobID,
							State:   v1alpha1.JobStateSucceeded,
							Message: "succeeded",
						}, nil
					}

				// A job recorded by a pre-upgrade operator, launched with the
				// local tier only.
				current := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.co), current)).To(Succeed())
				current.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
					JobID:         "lvms-only-job",
					Type:          v1alpha1.JobTypeProvision,
					State:         v1alpha1.JobStateSucceeded,
					ConfigVersion: "tiers:default",
					Timestamp:     metav1.NewTime(time.Now().Add(-time.Hour)),
				}}
				Expect(k8sClient.Status().Update(ctx, current)).To(Succeed())
				waitForCachedStorageObjects(current, f.nn)

				// The class the old install left on the guest.
				createLabeledStorageClass(ctx, f.nn.Name+"-default", f.nn.Name, "default")

				reconcile(f)

				Expect(*f.launches).To(BeEmpty(), "a kept job is never relaunched")
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse),
					"a leftover lvms class must not mark the cluster ready")
				Expect(condition.Message).To(ContainSubstring("launched only tiers excluded"),
					"the condition explains why no class counts")
			})

			It("installs a tier that appears after the guest was marked NoProvisionableTiers", func() {
				name := "caas-no-prov-reentry"
				createReadyTenantForStorage(ctx, name, testNamespace)
				co := createReadyClusterOrderFor(name, name+"-co")
				createCaaSKubeconfigWithData(co, name, envtestGuestKubeconfig())
				createCaaSTierHubSecret(name)

				// The catalog starts with the lvms-backed tier only.
				gold := newTestStorageTier("gold", "backend-vast-east")
				gold.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
				tiers := make([]*privatev1.StorageTier, 0, 2)
				tiers = append(tiers, newTestStorageTier("default", caasTierBackendID))

				launches := &[][]string{}
				provider := &mockProvisioningProvider{
					name: "caas-mock",
					triggerProvisionFunc: func(pctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
						if _, ok := resource.(*v1alpha1.ClusterOrder); ok {
							defs := provisioning.StorageTierDefinitionsFromContext(pctx)
							names := make([]string, 0, len(defs))
							for _, tier := range defs {
								names = append(names, tier.Name)
							}
							*launches = append(*launches, names)
						}
						return (&mockProvisioningProvider{}).TriggerProvision(pctx, resource)
					},
					getProvisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
						return provisioning.ProvisionStatus{
							JobID:   jobID,
							State:   v1alpha1.JobStateRunning,
							Message: "running",
						}, nil
					},
				}
				r := newCaaSReconciler(provider)
				r.TiersClient = &mockStorageTiersLister{
					listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
						return privatev1.StorageTiersListResponse_builder{Items: tiers}.Build(), nil
					},
				}
				r.BackendsClient = &mockStorageBackendsClient{
					listFunc: registeredBackendsClient(2).listFunc,
					getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
						if in.GetId() == caasTierBackendID {
							return newTestStorageBackendGetResponse("lvms"), nil
						}
						return privatev1.StorageBackendsGetResponse_builder{
							Object: endpointOnlyVASTBackend("backend-vast-east", "vast-east"),
						}.Build(), nil
					},
				}
				secrets := &preparationTestSecrets{}
				r.VASTNFSSecretsClient = secrets
				f := skipFixture{
					co: co, r: r, secrets: secrets, launches: launches,
					nn: types.NamespacedName{Name: name, Namespace: testNamespace},
				}

				// First reconcile: the whole catalog is excluded, so nothing
				// is provisioned and the guest is marked ready.
				reconcile(f)
				Expect(*f.launches).To(BeEmpty())
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(clusterStorageReasonNoProvisionableTiers))

				// A provisionable tier appears with a ready preparation.
				tiers = append(tiers, gold)
				prepare(f, "vast-east")
				reconcile(f)

				Expect(*f.launches).To(HaveLen(1),
					"a guest with nothing installed must re-enter provisioning when a provisionable tier appears")
				Expect((*f.launches)[0]).To(ConsistOf("gold"))
				condition = storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse),
					"provisioning must replace the stale NoProvisionableTiers ready state")
				Expect(condition.Reason).To(Equal(clusterStorageReasonProvisioning),
					"the launch reports provisioning until discovery establishes readiness")
			})

			It("says tiers were skipped when resolution drops them from a NoProvisionableTiers guest", func() {
				name := "caas-skip-message"
				createReadyTenantForStorage(ctx, name, testNamespace)
				co := createReadyClusterOrderFor(name, name+"-co")
				createCaaSKubeconfigWithData(co, name, envtestGuestKubeconfig())
				createCaaSTierHubSecret(name)
				// The VMaaS stage must resolve the local tier so the CaaS
				// stage runs despite the skipped one.
				createLabeledStorageClass(ctx, name+"-default", name, "default")

				gold := newTestStorageTier("gold", "backend-vast-east")
				gold.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
				tiers := make([]*privatev1.StorageTier, 0, 2)
				tiers = append(tiers, newTestStorageTier("default", caasTierBackendID), gold)

				// gold's backend is missing at first: resolution skips the
				// tier instead of failing the catalog.
				goldBackendReady := false
				launches := &[][]string{}
				provider := &mockProvisioningProvider{
					name: "caas-mock",
					triggerProvisionFunc: func(pctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
						if _, ok := resource.(*v1alpha1.ClusterOrder); ok {
							defs := provisioning.StorageTierDefinitionsFromContext(pctx)
							names := make([]string, 0, len(defs))
							for _, tier := range defs {
								names = append(names, tier.Name)
							}
							*launches = append(*launches, names)
						}
						return (&mockProvisioningProvider{}).TriggerProvision(pctx, resource)
					},
					getProvisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
						return provisioning.ProvisionStatus{
							JobID:   jobID,
							State:   v1alpha1.JobStateRunning,
							Message: "running",
						}, nil
					},
				}
				r := newCaaSReconciler(provider)
				r.TiersClient = &mockStorageTiersLister{
					listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
						return privatev1.StorageTiersListResponse_builder{Items: tiers}.Build(), nil
					},
				}
				r.BackendsClient = &mockStorageBackendsClient{
					listFunc: registeredBackendsClient(2).listFunc,
					getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
						if in.GetId() == caasTierBackendID {
							return newTestStorageBackendGetResponse("lvms"), nil
						}
						if !goldBackendReady {
							return nil, status.Error(codes.NotFound, "backend not found")
						}
						return privatev1.StorageBackendsGetResponse_builder{
							Object: endpointOnlyVASTBackend("backend-vast-east", "vast-east"),
						}.Build(), nil
					},
				}
				secrets := &preparationTestSecrets{}
				r.VASTNFSSecretsClient = secrets
				f := skipFixture{
					co: co, r: r, secrets: secrets, launches: launches,
					nn: types.NamespacedName{Name: name, Namespace: testNamespace},
				}

				// First reconcile: gold is skipped, so the guest is marked
				// ready by exclusion — and the message says a tier was
				// skipped, not excluded.
				reconcile(f)
				Expect(*f.launches).To(BeEmpty())
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue))
				Expect(condition.Reason).To(Equal(clusterStorageReasonNoProvisionableTiers))
				Expect(condition.Message).To(ContainSubstring("skipped during resolution"),
					"the message must distinguish skipped tiers from excluded ones")

				// The backend recovers and its preparation appears: the guest
				// re-enters provisioning and installs gold.
				goldBackendReady = true
				prepare(f, "vast-east")
				reconcile(f)
				Expect(*f.launches).To(HaveLen(1))
				Expect((*f.launches)[0]).To(ConsistOf("gold"))
			})

			It("judges a pre-upgrade job record without its lvms tiers", func() {
				f := newHoldFixture("caas-lvms-pre-upgrade")
				prepare(f, "vast-east")

				// A job recorded before the lvms exclusion, launched with the
				// local and gold tiers. The guest has only gold's class: new
				// installs never create an lvms class on a guest.
				f.r.ClusterStorageProvider.(*mockProvisioningProvider).getProvisionStatusFunc =
					func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
						return provisioning.ProvisionStatus{
							JobID:   jobID,
							State:   v1alpha1.JobStateSucceeded,
							Message: "succeeded",
						}, nil
					}
				current := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(f.co), current)).To(Succeed())
				current.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
					JobID:         "pre-upgrade-job",
					Type:          v1alpha1.JobTypeProvision,
					State:         v1alpha1.JobStateRunning,
					ConfigVersion: "tiers:default,gold",
					Timestamp:     metav1.NewTime(time.Now().Add(-time.Hour)),
				}}
				Expect(k8sClient.Status().Update(ctx, current)).To(Succeed())
				waitForCachedStorageObjects(current, f.nn)

				createLabeledStorageClass(ctx, f.nn.Name+"-gold", f.nn.Name, "gold")

				reconcile(f)

				Expect(*f.launches).To(BeEmpty(), "a kept job is polled, never relaunched")
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
				Expect(condition.Message).NotTo(ContainSubstring("default"),
					"the lvms tier must not be reported missing or skipped")
			})

			It("does not add a skipped tier when its preparation arrives later", func() {
				f := newSkipFixture("caas-skip-arrives-later", true, map[string]string{"gold": "vast-east"})
				install(f, "default")
				Expect(storageReady(f).Status).To(Equal(metav1.ConditionTrue))

				prepare(f, "vast-east")
				reconcile(f)
				Expect(*f.launches).To(HaveLen(1), "no class job may run again")
				Expect(storageReady(f).Status).To(Equal(metav1.ConditionTrue))
			})

			It("goes ready without a tier whose preparation arrives while the job runs", func() {
				f := newSkipFixture("caas-skip-mid-job-secret", true, map[string]string{"gold": "vast-east"})
				reconcile(f)
				Expect(*f.launches).To(Equal([][]string{{"default"}}))

				prepare(f, "vast-east")
				createLabeledStorageClass(ctx, f.nn.Name+"-default", f.nn.Name, "default")
				reconcile(f)
				reconcile(f)
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
				Expect(condition.Message).To(ContainSubstring(`skipped: "gold"`))
				Expect(*f.launches).To(HaveLen(1), "the succeeded job must not run again")
			})

			It("goes ready without a tier created while the job runs", func() {
				f := newSkipFixture("caas-skip-mid-job-tier", true, nil)
				reconcile(f)
				Expect(*f.launches).To(Equal([][]string{{"default"}}))

				f.r.TiersClient = &mockStorageTiersLister{
					listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
						return privatev1.StorageTiersListResponse_builder{Items: []*privatev1.StorageTier{
							newTestStorageTier("default", caasTierBackendID), newTestStorageTier("bronze", caasTierBackendID),
						}}.Build(), nil
					},
				}
				createLabeledStorageClass(ctx, f.nn.Name+"-default", f.nn.Name, "default")
				reconcile(f)
				reconcile(f)
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
				Expect(condition.Message).To(ContainSubstring(`skipped: "bronze"`))
				Expect(*f.launches).To(HaveLen(1), "the succeeded job must not run again")
			})

			It("still requires a launched tier whose preparation disappears while the job runs", func() {
				f := newSkipFixture("caas-skip-mid-job-gone", true, map[string]string{"gold": "vast-east"})
				prepare(f, "vast-east")
				reconcile(f)
				Expect(*f.launches).To(HaveLen(1))
				Expect((*f.launches)[0]).To(ConsistOf("default", "gold"))

				f.secrets.items = nil
				createLabeledStorageClass(ctx, f.nn.Name+"-default", f.nn.Name, "default")
				reconcile(f)
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse), "the job was given gold, so its class must exist")
				Expect(condition.Message).NotTo(ContainSubstring("skipped"))
			})

			It("relaunches a failed job with the tiers that are ready by then", func() {
				f := newSkipFixture("caas-skip-failed-job", true, map[string]string{"gold": "vast-east"})
				provider := f.r.ClusterStorageProvider.(*mockProvisioningProvider)
				failed := false
				provider.getProvisionStatusFunc = func(_ context.Context, resource client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					// The Tenant's VMaaS storage job uses the same provider.
					if _, isOrder := resource.(*v1alpha1.ClusterOrder); isOrder && !failed {
						failed = true
						return provisioning.ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateFailed, Message: "failed"}, nil
					}
					return provisioning.ProvisionStatus{JobID: jobID, State: v1alpha1.JobStateSucceeded}, nil
				}
				reconcile(f)
				Expect(*f.launches).To(Equal([][]string{{"default"}}))
				prepare(f, "vast-east")
				reconcile(f)
				reconcile(f)
				Expect(*f.launches).To(HaveLen(2))
				Expect((*f.launches)[1]).To(ConsistOf("default", "gold"))
			})

			It("retries instead of skipping a tier whose backend lookup fails", func() {
				f := newSkipFixture("caas-skip-lookup-fails", true,
					map[string]string{"gold": "vast-east"}, "backend-vast-east")
				prepare(f, "vast-east")

				result := reconcile(f)
				Expect(*f.launches).To(BeEmpty(), "a failed lookup must not install without the tier")
				expectUnreadable(f)
				Expect(result.RequeueAfter).To(BeNumerically(">", 0), "the lookup must be retried")

				tenant := &v1alpha1.Tenant{}
				Expect(k8sClient.Get(ctx, f.nn, tenant)).To(Succeed())
				Expect(tenant.Status.StorageBackends).To(ContainElement(SatisfyAll(
					HaveField("Name", "backend-vast-east"),
					HaveField("Message", ContainSubstring("backend lookup unavailable")),
				)), "the failure must come from the preparation lookup, not the tier catalog")
			})

			It("retries instead of skipping a tier whose preparation Secret cannot be read", func() {
				f := newSkipFixture("caas-skip-reads-down", true, map[string]string{"gold": "vast-east"})
				f.r.VASTNFSSecretsClient = unavailableVASTNFSSecrets{}

				reconcile(f)
				Expect(*f.launches).To(BeEmpty(), "a SecretsService outage must not install without the tier")
				expectUnreadable(f)

				tenant := &v1alpha1.Tenant{}
				Expect(k8sClient.Get(ctx, f.nn, tenant)).To(Succeed())
				// Called directly: other stages of the Tenant reconcile requeue too.
				waitForCachedStorageObjects(f.co, f.nn)
				result, err := f.r.handleCaaSUpdateWithTiers(ctx, tenant, nil, nil, true, false)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(pollInterval), "the cluster stage must retry the read")
				Expect(tenant.Status.StorageBackends).To(ContainElement(SatisfyAll(
					HaveField("Name", "backend-vast-east"),
					HaveField("Ready", false),
					HaveField("Message", ContainSubstring("temporarily unreadable")),
				)))
			})

			It("keeps polling the Tenant's own storage job while a cluster waits for an outage to end", func() {
				f := newSkipFixture("caas-skip-vmaas-poll", true, map[string]string{"gold": "vast-east"})
				createLabeledStorageClass(ctx, f.nn.Name+"-default", f.nn.Name, "default")
				tenant := &v1alpha1.Tenant{}
				Expect(k8sClient.Get(ctx, f.nn, tenant)).To(Succeed())
				tenant.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
					JobID: "vmaas-job", Type: v1alpha1.JobTypeProvision, State: v1alpha1.JobStateRunning, Timestamp: metav1.Now(),
				}}
				Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())
				f.r.VASTNFSSecretsClient = unavailableVASTNFSSecrets{}

				reconcile(f)
				Expect(k8sClient.Get(ctx, f.nn, tenant)).To(Succeed())
				Expect(tenant.Status.ClusterStorageJobs[0].State).To(Equal(v1alpha1.JobStateSucceeded))
				Expect(*f.launches).To(BeEmpty())
			})

			DescribeTable("finishes a running job when its only tier stops being ready",
				func(name string, breakPreparation func(f skipFixture)) {
					f := newSkipFixture(name, false, map[string]string{"gold": "vast-east"})
					prepare(f, "vast-east")
					reconcile(f)
					Expect(*f.launches).To(Equal([][]string{{"gold"}}))

					breakPreparation(f)
					createLabeledStorageClass(ctx, f.nn.Name+"-gold", f.nn.Name, "gold")
					reconcile(f)
					condition := storageReady(f)
					Expect(condition).NotTo(BeNil())
					Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
					Expect(*f.launches).To(HaveLen(1))
				},
				Entry("its Secret is deleted", "caas-skip-only-tier-gone", func(f skipFixture) { f.secrets.items = nil }),
				Entry("its Secret cannot be read", "caas-skip-only-tier-down", func(f skipFixture) {
					f.r.VASTNFSSecretsClient = unavailableVASTNFSSecrets{}
				}),
			)

			It("reports why the cluster waits when no tier is ready, and installs once one is", func() {
				f := newSkipFixture("caas-skip-none-ready", false, map[string]string{"gold": "vast-east"})

				reconcile(f)
				Expect(*f.launches).To(BeEmpty())
				condition := storageReady(f)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(tenantReasonVASTNFSPreparationNotReady))
				Expect(condition.Message).To(Equal("Waiting for VAST NFS preparation in SecretsService"))
				Expect(tenantEntries(f)).To(ContainElement(v1alpha1.ClusterStorageStatus{
					ClusterName: f.co.Name, Ready: false, Reason: tenantReasonVASTNFSPreparationNotReady,
				}))

				prepare(f, "vast-east")
				reconcile(f)
				Expect(*f.launches).To(Equal([][]string{{"gold"}}))
				Expect(storageReady(f).Reason).To(Equal(clusterStorageReasonProvisioning), "the wait is over")
				createLabeledStorageClass(ctx, f.nn.Name+"-gold", f.nn.Name, "gold")
				reconcile(f)
				Expect(storageReady(f).Status).To(Equal(metav1.ConditionTrue))
				Expect(tenantEntries(f)).To(ContainElement(v1alpha1.ClusterStorageStatus{
					ClusterName: f.co.Name, Ready: true, Reason: v1alpha1.TenantReasonFound,
				}))
			})

			It("lets a cluster be deleted while no tier is ready", func() {
				f := newSkipFixture("caas-skip-none-deleted", false, map[string]string{"gold": "vast-east"})
				reconcile(f)
				Expect(storageReady(f)).NotTo(BeNil())

				waitForCachedStorageObjects(f.co, f.nn)
				Expect(k8sClient.Delete(ctx, f.co)).To(Succeed())
				// The cache may still list the deleted cluster for this reconcile.
				_, err := f.r.Reconcile(ctx, storageReconcileRequest(f.nn))
				Expect(err).NotTo(HaveOccurred())
				err = k8sClient.Get(ctx, client.ObjectKeyFromObject(f.co), &v1alpha1.ClusterOrder{})
				Expect(apierrors.IsNotFound(err)).To(BeTrue(), "nothing was installed, so nothing may hold the deletion: %v", err)

				Eventually(func(g Gomega) {
					_, err := f.r.Reconcile(ctx, storageReconcileRequest(f.nn))
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(tenantEntries(f)).NotTo(ContainElement(HaveField("ClusterName", f.co.Name)))
				}, 5*time.Second, 50*time.Millisecond).Should(Succeed(), "the Tenant must drop the deleted cluster")
			})

			It("skips the wait reason for a cluster that is already gone", func() {
				f := newSkipFixture("caas-skip-none-gone", false, map[string]string{"gold": "vast-east"})
				Expect(k8sClient.Delete(ctx, f.co)).To(Succeed())
				Expect(f.r.patchClusterStorageHeld(ctx, client.ObjectKeyFromObject(f.co),
					tenantReasonVASTNFSPreparationNotReady, "waiting")).To(Succeed())
			})

			It("leaves the cluster untouched when the catalog has no tiers", func() {
				f := newSkipFixture("caas-skip-empty-catalog", false, nil)

				reconcile(f)
				Expect(*f.launches).To(BeEmpty())
				Expect(storageReady(f)).To(BeNil())
			})
		})

		Context("tiers added after a cluster's storage is ready", func() {
			// installedClusterWithLaterVASTNFSTier builds a tenant whose
			// ClusterOrder storage was installed with the "default" tier and
			// reports ClusterStorageReady=True, and whose catalog then gains a
			// VAST NFS tier on a new backend. secrets starts without the new
			// backend's preparation.
			installedClusterWithLaterVASTNFSTier := func(name string) (
				*v1alpha1.ClusterOrder, *StorageReconciler, *preparationTestSecrets, *[]string,
			) {
				createReadyTenantForStorage(ctx, name, testNamespace)
				createCaaSTierHubSecret(name)
				co := createReadyClusterOrderFor(name, name+"-co")
				createCaaSKubeconfigWithData(co, name, envtestGuestKubeconfig())
				// envtest is both the hub and the guest here: this class is the
				// cluster's installed "default" class.
				createLabeledStorageClass(ctx, name+"-default", name, "default")

				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
				controllerutil.AddFinalizer(co, clusterStorageFinalizer)
				Expect(k8sClient.Update(ctx, co)).To(Succeed())
				co.SetStatusCondition(string(v1alpha1.ClusterOrderConditionClusterStorageReady),
					metav1.ConditionTrue, "StorageClasses are ready", v1alpha1.TenantReasonFound)
				co.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
					JobID:     "installed-cluster-storage",
					Type:      v1alpha1.JobTypeProvision,
					State:     v1alpha1.JobStateSucceeded,
					Timestamp: metav1.Now(),
				}}
				Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())
				Eventually(func(g Gomega) {
					cached := &v1alpha1.ClusterOrder{}
					g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(co), cached)).To(Succeed())
					g.Expect(cached.IsStatusConditionTrue(
						string(v1alpha1.ClusterOrderConditionClusterStorageReady))).To(BeTrue())
				}, 5*time.Second, 10*time.Millisecond).Should(Succeed())

				nfsTier := newTestStorageTier("gold", "backend-vast")
				nfsTier.GetSpec().SetProtocol(privatev1.StorageProtocol_STORAGE_PROTOCOL_NFS)
				provider, triggered := newRecordingProvider()
				r := newCaaSReconciler(provider)
				r.TiersClient = &mockStorageTiersLister{
					listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
						return privatev1.StorageTiersListResponse_builder{Items: []*privatev1.StorageTier{
							newTestStorageTier("default", caasTierBackendID), nfsTier,
						}}.Build(), nil
					},
				}
				r.BackendsClient = &mockStorageBackendsClient{
					listFunc: registeredBackendsClient(2).listFunc,
					getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
						if in.GetId() == "backend-vast" {
							return privatev1.StorageBackendsGetResponse_builder{
								Object: endpointOnlyVASTBackend("backend-vast", "vast-east"),
							}.Build(), nil
						}
						// ceph, not lvms: the "default" tier must stay eligible
						// for CaaS dispatch (lvms is excluded).
						return newTestStorageBackendGetResponse("ceph"), nil
					},
				}
				secrets := &preparationTestSecrets{}
				r.VASTNFSSecretsClient = secrets
				return co, r, secrets, triggered
			}

			expectStillInstalled := func(co *v1alpha1.ClusterOrder, triggered *[]string) {
				current := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), current)).To(Succeed())
				condition := apimeta.FindStatusCondition(current.Status.Conditions,
					string(v1alpha1.ClusterOrderConditionClusterStorageReady))
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionTrue), "reason %q: %s", condition.Reason, condition.Message)
				Expect(*triggered).NotTo(ContainElement("ClusterOrder"))
			}

			It("keeps an installed cluster ready while the new tier's preparation is missing", func() {
				co, r, _, triggered := installedClusterWithLaterVASTNFSTier("caas-later-tier-missing")

				_, err := r.Reconcile(ctx, storageReconcileRequest(
					types.NamespacedName{Name: "caas-later-tier-missing", Namespace: testNamespace}))
				Expect(err).NotTo(HaveOccurred())
				expectStillInstalled(co, triggered)
			})

			It("keeps an installed cluster ready after the new tier's preparation arrives", func() {
				name := "caas-later-tier-arrives"
				co, r, secrets, triggered := installedClusterWithLaterVASTNFSTier(name)
				nn := types.NamespacedName{Name: name, Namespace: testNamespace}

				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				Expect(err).NotTo(HaveOccurred())

				secrets.items = []*privatev1.Secret{{
					Id:       "vast-preparation",
					Metadata: privatev1.Metadata_builder{Tenant: "system", Name: name + "--vast-east"}.Build(),
					Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
				}}
				waitForCachedStorageObjects(co, nn)
				_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
				Expect(err).NotTo(HaveOccurred())
				expectStillInstalled(co, triggered)
			})
		})

		It("should trigger CaaS provisioning for Ready ClusterOrder with backend ready", func() {
			tenantName := "caas-prov-trigger"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			// This spec covers the case where a VMaaS StorageClass exists for
			// the tenant. The no-StorageClass cases are covered by the specs
			// below.
			createLabeledStorageClass(ctx, tenantName+"-vmaas-sc", tenantName, "default")

			co := newClusterOrder("caas-prov-co-1", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { deleteClusterOrderForTest(co) })

			co.Status.Phase = v1alpha1.ClusterOrderPhaseReady
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			// ClusterStorageProvider triggers provisioning; the kubeconfig
			// retrieval returns nil (no HCP) so the controller sets
			// KubeConfigNotAvailable and continues.
			clusterProvider := &mockProvisioningProvider{name: "caas-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// ClusterOrder should have the storage finalizer and
			// KubeConfigNotAvailable condition
			expectCaaSTriggered(co)
		})

		It("should trigger CaaS provisioning when no VMaaS StorageClass exists", func() {
			tenantName := "caas-nosc-trigger"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-trigger")
			createCaaSKubeconfig(co, "caas-nosc-trigger")

			r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).To(ContainElement(clusterStorageFinalizer))
			Expect(updatedCO.Status.ClusterStorageJobs).To(HaveLen(1))
			Expect(updatedCO.Status.ClusterStorageJobs[0].ConfigVersion).NotTo(BeEmpty(),
				"CaaS provision jobs must record the resolved tier catalog version")
		})

		// Pins the guarantee documented on StorageReconciler.VMaaSCSIDriverInstallEnabled:
		// the gate wraps only the Tenant storage-dispatch contexts, so the
		// ClusterOrder/CaaS dispatch never carries csi_driver_install_enabled —
		// its playbook path never runs the install role.
		It("never passes csi_driver_install_enabled on the CaaS dispatch path", func() {
			tenantName := "caas-no-csi-flag"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-no-csi-flag-co")
			// Without a kubeconfig the controller only records
			// KubeConfigNotAvailable; the fixture makes the dispatch launch.
			createCaaSKubeconfig(co, "no-csi-flag")

			var caasExtraVars map[string]any
			sawCaaSTrigger := false
			clusterProvider := &mockProvisioningProvider{
				name: "caas-mock",
				triggerProvisionFunc: func(ctx context.Context, resource client.Object) (*provisioning.ProvisionResult, error) {
					if _, ok := resource.(*v1alpha1.ClusterOrder); ok {
						caasExtraVars = provisioning.AAPExtraVarsFromContext(ctx)
						sawCaaSTrigger = true
					}
					return &provisioning.ProvisionResult{JobID: "mock-job-id", InitialState: v1alpha1.JobStatePending}, nil
				},
			}
			r := newCaaSTierReconciler(clusterProvider)
			r.VMaaSCSIDriverInstallEnabled = true

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// The finalizer proves the CaaS stage processed the order; the
			// Pending mock job leaves ClusterStorageReady unset, so the full
			// expectCaaSTriggered assertion does not apply here.
			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).To(ContainElement(clusterStorageFinalizer))
			Expect(sawCaaSTrigger).To(BeTrue(), "the CaaS dispatch must have triggered its provider")
			Expect(caasExtraVars).NotTo(HaveKey("csi_driver_install_enabled"),
				"the ClusterOrder/CaaS dispatch context must never carry csi_driver_install_enabled")
		})

		It("should trigger CaaS provisioning when VMaaS StorageClasses are ambiguous", func() {
			tenantName := "caas-nosc-ambiguous"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			createLabeledStorageClass(ctx, tenantName+"-sc-1", tenantName, "default")
			createLabeledStorageClass(ctx, tenantName+"-sc-2", tenantName, "default")
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-ambiguous")

			r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			expectCaaSTriggered(co)

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.TenantReasonMultipleFound))
		})

		// Regression guard: with no VMaaS StorageClass resolved and CaaS
		// ClusterOrders present, the Tenant-level VMaaS cluster storage job is
		// still launched.
		It("should still launch the VMaaS cluster storage job when CaaS ClusterOrders exist and no VMaaS StorageClass resolves", func() {
			tenantName := "caas-nosc-vmaas-guard"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			createReadyClusterOrderFor(tenantName, "caas-nosc-co-vmaas-guard")

			clusterProvider, triggered := newRecordingProvider()
			r := newCaaSReconciler(clusterProvider)
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(*triggered).To(ContainElement("Tenant"))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))
			Expect(tenant.Status.ClusterStorageJobs).To(HaveLen(1))
			Expect(tenant.Status.ClusterStorageJobs[0].Type).To(Equal(v1alpha1.JobTypeProvision))
		})

		// Regression guard: Stage 1 stopping the reconcile keeps the CaaS stage
		// from running.
		It("should not trigger CaaS provisioning while backend readiness stops the reconcile", func() {
			tenantName := "caas-nosc-stage1-guard"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-stage1-guard")

			r := newCaaSReconciler(&mockProvisioningProvider{name: "caas-mock"})
			r.BackendsClient = registeredBackendsClient(1)

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageBackendJobs).To(HaveLen(1))

			expectCaaSNotTriggered(co)
		})

		// Regression guard: with no backend registered Stage 1 lets the
		// reconcile continue but backends are not ready, so the CaaS stage
		// must not run.
		It("should not trigger CaaS provisioning when no backend is ready and no VMaaS StorageClass resolves", func() {
			tenantName := "caas-nosc-noprov-guard"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-noprov-guard")

			r := newCaaSReconciler(&mockProvisioningProvider{name: "caas-mock"})
			r.BackendsClient = registeredBackendsClient(0)

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))

			expectCaaSNotTriggered(co)
		})

		// Regression guard: ambiguous VMaaS StorageClasses do not open the CaaS
		// stage when no backend is ready.
		It("should not trigger CaaS provisioning when VMaaS StorageClasses are ambiguous and no backend is ready", func() {
			tenantName := "caas-nosc-ambig-noprov"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createLabeledStorageClass(ctx, tenantName+"-sc-1", tenantName, "default")
			createLabeledStorageClass(ctx, tenantName+"-sc-2", tenantName, "default")
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-ambig-noprov")

			r := newCaaSReconciler(&mockProvisioningProvider{name: "caas-mock"})
			r.BackendsClient = registeredBackendsClient(0)

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			storageCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(storageCond).NotTo(BeNil())
			Expect(storageCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(storageCond.Reason).To(Equal(v1alpha1.TenantReasonMultipleFound))
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))

			expectCaaSNotTriggered(co)
		})

		// Regression guard: tiers resolve but no backend is ready, so the VMaaS
		// stage runs and the CaaS stage does not.
		It("should not trigger CaaS provisioning when tiers resolve but no backend is ready", func() {
			tenantName := "caas-nosc-tiers-nobackend"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-tiers-nobackend")

			r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
			fakeRecorder := events.NewFakeRecorder(100)
			r.Recorder = fakeRecorder
			// Zero registered backends, but the tier's backend still resolves.
			// ceph, not lvms: an lvms-backed tier would skip the CaaS stage
			// for exclusion rather than backend readiness.
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: registeredBackendsClient(0).listFunc,
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("ceph"), nil
				},
			}

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))
			storageCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(storageCond).NotTo(BeNil())
			Expect(storageCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(storageCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))

			expectCaaSNotTriggered(co)

			// The gate is shut because no backend is ready, not because a tier
			// was skipped.
			Expect(drainEvents(fakeRecorder)).NotTo(ContainElement(ContainSubstring("StorageTiersSkipped")))
		})

		// The legacy fallback (no TiersClient, any tenant-labelled Secret counts
		// as ready) does not open the CaaS stage without a VMaaS StorageClass.
		It("should not trigger CaaS provisioning in legacy mode when no tier definitions resolve", func() {
			tenantName := "caas-nosc-legacy-notiers"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-legacy-notiers")

			r := newCaaSReconciler(&mockProvisioningProvider{name: "caas-mock"})
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue))

			expectCaaSNotTriggered(co)
		})

		It("should return the CaaS error when the CaaS launch fails and the VMaaS launch succeeds", func() {
			tenantName := "caas-nosc-caasfail"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-caasfail")
			createCaaSKubeconfig(co, "caasfail")

			r := newCaaSTierReconciler(newFailingProvider(isClusterOrder, "caas launch failed"))
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(MatchError(ContainSubstring("caas launch failed")))

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Status.Conditions).To(ContainElement(SatisfyAll(
				HaveField("Type", string(v1alpha1.ClusterOrderConditionClusterStorageReady)),
				HaveField("Status", metav1.ConditionFalse),
				HaveField("Reason", "ProvisionFailed"),
			)))
		})

		// newCaaSSkippedTierReconciler builds a CaaS reconciler with two OSAC
		// tiers: "default" resolves on caasTierBackendID, while the backend of
		// "missing" is not found, so that tier is skipped.
		newCaaSSkippedTierReconciler := func() *StorageReconciler {
			r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("default", caasTierBackendID),
							newTestStorageTier("missing", "backend-missing"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: registeredBackendsClient(1).listFunc,
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					if in.GetId() == caasTierBackendID {
						// ceph, not lvms: the "default" tier must stay eligible
						// for CaaS dispatch (lvms is excluded).
						return newTestStorageBackendGetResponse("ceph"), nil
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			}
			return r
		}

		// Regression guard: the skipped-tier gate applies only when no VMaaS
		// StorageClass resolves. With one resolved, the CaaS stage still runs.
		It("should still trigger CaaS provisioning when a VMaaS StorageClass resolves and some tier definitions are skipped", func() {
			tenantName := "caas-sc-tier-skipped"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			createLabeledStorageClass(ctx, tenantName+"-vmaas-sc", tenantName, "default")
			co := createReadyClusterOrderFor(tenantName, "caas-sc-co-tier-skipped")

			r := newCaaSSkippedTierReconciler()
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			expectCaaSTriggered(co)
		})

		// One tier's backend resolves and has its hub Secret, but another tier's
		// backend is not found, so that tier is skipped. The CaaS stage must not
		// run on the no-StorageClass path while any tier is skipped.
		It("should not trigger CaaS provisioning when some tier definitions are skipped", func() {
			tenantName := "caas-nosc-tier-skipped"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-tier-skipped")

			r := newCaaSSkippedTierReconciler()
			fakeRecorder := events.NewFakeRecorder(100)
			r.Recorder = fakeRecorder

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue))
			storageCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(storageCond).NotTo(BeNil())
			Expect(storageCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(storageCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))

			expectCaaSNotTriggered(co)

			Expect(drainEvents(fakeRecorder)).To(ContainElement(SatisfyAll(
				ContainSubstring(corev1.EventTypeWarning),
				ContainSubstring("StorageTiersSkipped"),
			)))
		})

		// With every tier skipped no tier definition resolves, yet an existing hub
		// Secret still reports the backends ready, so the warning must still explain
		// why CaaS is held back.
		It("should emit StorageTiersSkipped when every tier definition is skipped", func() {
			tenantName := "caas-nosc-all-skipped"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-all-skipped")

			r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{newTestStorageTier("missing", "backend-missing")},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: registeredBackendsClient(1).listFunc,
				getFunc: func(context.Context, *privatev1.StorageBackendsGetRequest, ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return nil, status.Error(codes.NotFound, "not found")
				},
			}
			fakeRecorder := events.NewFakeRecorder(100)
			r.Recorder = fakeRecorder

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue))

			expectCaaSNotTriggered(co)

			Expect(drainEvents(fakeRecorder)).To(ContainElement(SatisfyAll(
				ContainSubstring(corev1.EventTypeWarning),
				ContainSubstring("StorageTiersSkipped"),
			)))
		})

		It("should return the VMaaS error when both the VMaaS and the CaaS launches fail", func() {
			tenantName := "caas-nosc-bothfail"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-bothfail")
			createCaaSKubeconfig(co, "bothfail")

			r := newCaaSTierReconciler(newFailingProviderFor(func(resource client.Object) error {
				switch resource.(type) {
				case *v1alpha1.Tenant:
					return errors.New("vmaas launch failed")
				case *v1alpha1.ClusterOrder:
					return errors.New("caas launch failed")
				}
				return nil
			}))
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(MatchError(ContainSubstring("vmaas launch failed")))
			Expect(err).NotTo(MatchError(ContainSubstring("caas launch failed")))

			// The CaaS stage ran too.
			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Status.Conditions).To(ContainElement(SatisfyAll(
				HaveField("Type", string(v1alpha1.ClusterOrderConditionClusterStorageReady)),
				HaveField("Status", metav1.ConditionFalse),
				HaveField("Reason", "ProvisionFailed"),
			)))
		})

		It("should trigger both the Tenant and the ClusterOrder jobs and requeue at the poll interval", func() {
			tenantName := "caas-nosc-both-jobs"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-both-jobs")
			createCaaSKubeconfig(co, "both-jobs")

			clusterProvider, triggered := newRecordingProvider()
			r := newCaaSTierReconciler(clusterProvider)
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(*triggered).To(ContainElements("Tenant", "ClusterOrder"))
			Expect(result.RequeueAfter).To(Equal(pollInterval))
		})

		It("should keep the VMaaS requeue when CaaS provisioning also ran", func() {
			tenantName := "caas-nosc-requeue"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-requeue")

			r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// The VMaaS cluster storage job was launched, so its requeue is kept.
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).To(ContainElement(clusterStorageFinalizer))
		})

		It("should run the CaaS stage when the VMaaS cluster storage job cannot be launched", func() {
			tenantName := "caas-nosc-launchfail"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createCaaSTierHubSecret(tenantName)
			co := createReadyClusterOrderFor(tenantName, "caas-nosc-co-launchfail")

			r := newCaaSTierReconciler(newFailingProvider(isTenant, "launch failed"))
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			result, err := r.Reconcile(ctx, storageReconcileRequest(nn))

			Expect(err).To(MatchError(ContainSubstring("launch failed")))
			Expect(result).To(Equal(ctrl.Result{}))

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).To(ContainElement(clusterStorageFinalizer))
		})

		It("sends kind ClusterOrder in the first CaaS storage job payload", func() {
			// The reconcile that adds the storage finalizer updates the
			// ClusterOrder, which clears its TypeMeta, and then launches the
			// first storage job in the same pass.
			const hcNamespace = "clusters-caas-kind"
			const hcName = "kind-hcp"
			const hcpNamespace = hcNamespace + "-" + hcName
			for _, nsName := range []string{hcNamespace, hcpNamespace} {
				ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}}
				if err := k8sClient.Create(ctx, ns); err != nil {
					Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
				}
			}
			kubeconfigSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "admin-kubeconfig", Namespace: hcpNamespace},
				Data:       map[string][]byte{"kubeconfig": []byte("apiVersion: v1\nclusters: []\n")},
			}
			Expect(k8sClient.Create(ctx, kubeconfigSecret)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, kubeconfigSecret))).To(Succeed())
			})
			hcp := &hypershiftv1beta1.HostedControlPlane{
				ObjectMeta: metav1.ObjectMeta{Name: hcName, Namespace: hcpNamespace},
			}
			Expect(k8sClient.Create(ctx, hcp)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, hcp))).To(Succeed())
			})
			hcp.Status.KubeConfig = &hypershiftv1beta1.KubeconfigSecretRef{Name: "admin-kubeconfig", Key: "kubeconfig"}
			Expect(k8sClient.Status().Update(ctx, hcp)).To(Succeed())

			tenantName := "caas-prov-kind"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			createLabeledStorageClass(ctx, tenantName+"-vmaas-sc", tenantName, "default")

			co := newClusterOrder("caas-prov-kind-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(deleteClusterOrderFixture, co)
			co.Status.Phase = v1alpha1.ClusterOrderPhaseReady
			co.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: hcName,
			}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			aapClient := &capturingAAPClient{}
			clusterProvider := provisioning.NewAAPProvider(aapClient, "create-cluster-storage", "delete-cluster-storage")
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(aapClient.launchFor(co.Name)).NotTo(BeNil(), "no storage job launched for the ClusterOrder")
			}).WithTimeout(10 * time.Second).Should(Succeed())

			resource := aapClient.launchFor(co.Name)
			Expect(resource).To(HaveKeyWithValue("kind", "ClusterOrder"))
			Expect(resource).To(HaveKeyWithValue("apiVersion", v1alpha1.GroupVersion.String()))
		})

		It("should skip CaaS provisioning for non-Ready ClusterOrders", func() {
			tenantName := "caas-prov-skip-notready"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)

			co := newClusterOrder("caas-prov-co-notready", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, co) })

			co.Status.Phase = v1alpha1.ClusterOrderPhaseProgressing
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			clusterProvider := &mockProvisioningProvider{name: "caas-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).NotTo(ContainElement(clusterStorageFinalizer))
		})

		Context("CSI driver install gate", func() {
			// setupGatedClusterOrder creates a Ready tenant with a resolving
			// tier catalog and a Ready ClusterOrder with an admin kubeconfig,
			// so the only thing that can hold the storage job is the CSI gate.
			setupGatedClusterOrder := func(name string) (types.NamespacedName, *v1alpha1.ClusterOrder) {
				tenantName := "csigate-" + name
				createReadyTenantForStorage(ctx, tenantName, testNamespace)
				createCaaSTierHubSecret(tenantName)
				co := createReadyClusterOrderFor(tenantName, "csigate-co-"+name)
				createCaaSKubeconfig(co, "csigate-"+name)
				return types.NamespacedName{Name: tenantName, Namespace: testNamespace}, co
			}

			// setCSIDriverReady sets the CSIDriverReady condition on the
			// ClusterOrder and waits until the cached client sees it.
			setCSIDriverReady := func(co *v1alpha1.ClusterOrder, condStatus metav1.ConditionStatus, reason, message string) {
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
				co.SetStatusCondition(string(v1alpha1.ClusterOrderConditionCSIDriverReady), condStatus, message, reason)
				Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())
				Eventually(func(g Gomega) {
					cached := &v1alpha1.ClusterOrder{}
					g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(co), cached)).To(Succeed())
					cond := apimeta.FindStatusCondition(cached.Status.Conditions,
						string(v1alpha1.ClusterOrderConditionCSIDriverReady))
					g.Expect(cond).NotTo(BeNil())
					g.Expect(cond.Status).To(Equal(condStatus))
					g.Expect(cond.Reason).To(Equal(reason))
				}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
			}

			// expectStorageHeld asserts that no cluster storage job ran for the
			// ClusterOrder and that ClusterStorageReady is False with reason.
			expectStorageHeld := func(co *v1alpha1.ClusterOrder, triggered *[]string, reason string) *metav1.Condition {
				Expect(*triggered).NotTo(ContainElement("ClusterOrder"))
				updatedCO := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				Expect(updatedCO.Status.ClusterStorageJobs).To(BeEmpty())
				cond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
					string(v1alpha1.ClusterOrderConditionClusterStorageReady))
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal(reason))
				return cond
			}

			// expectStorageLaunched asserts that the cluster storage job was
			// launched for the ClusterOrder.
			expectStorageLaunched := func(co *v1alpha1.ClusterOrder, triggered *[]string) {
				Expect(*triggered).To(ContainElement("ClusterOrder"))
				updatedCO := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				Expect(updatedCO.Status.ClusterStorageJobs).To(HaveLen(1))
				Expect(updatedCO.Status.ClusterStorageJobs[0].Type).To(Equal(v1alpha1.JobTypeProvision))
			}

			// waitForCachedTenantFinalizer waits until the cached client sees the
			// storage finalizer the first reconcile added, so a second reconcile
			// does not repeat the finalizer update from a stale Tenant.
			waitForCachedTenantFinalizer := func(nn types.NamespacedName) {
				Eventually(func(g Gomega) {
					cachedTenant := &v1alpha1.Tenant{}
					g.Expect(indexedClient.Get(ctx, nn, cachedTenant)).To(Succeed())
					g.Expect(cachedTenant.Finalizers).To(ContainElement(storageFinalizer))
				}, 5*time.Second, 10*time.Millisecond).Should(Succeed())
			}

			reconcileGated := func(nn types.NamespacedName, csiInstallEnabled bool) *[]string {
				clusterProvider, triggered := newRecordingProvider()
				r := newCaaSTierReconciler(clusterProvider)
				r.CSIInstallEnabled = csiInstallEnabled
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				Expect(err).NotTo(HaveOccurred())
				return triggered
			}

			It("holds the storage job while CSIDriverReady is absent", func() {
				nn, co := setupGatedClusterOrder("absent")

				triggered := reconcileGated(nn, true)

				expectStorageHeld(co, triggered, "CSIDriverInstallPending")
			})

			It("holds the storage job while the CSI install job is running", func() {
				nn, co := setupGatedClusterOrder("installing")
				setCSIDriverReady(co, metav1.ConditionFalse,
					v1alpha1.ClusterOrderReasonCSIDriverInstalling, "CSI install job is running")

				triggered := reconcileGated(nn, true)

				expectStorageHeld(co, triggered, "CSIDriverInstallPending")
			})

			It("holds the storage job and points at the install job when it failed", func() {
				nn, co := setupGatedClusterOrder("failed")
				setCSIDriverReady(co, metav1.ConditionFalse,
					v1alpha1.ClusterOrderReasonCSIDriverInstallFailed, "AAP job 42 failed")

				triggered := reconcileGated(nn, true)

				cond := expectStorageHeld(co, triggered, v1alpha1.ClusterOrderReasonCSIDriverInstallFailed)
				Expect(cond.Message).To(Equal("CSI driver install failed: AAP job 42 failed"))
			})

			It("relays a CSI install launch failure without pointing at an empty job list", func() {
				nn, co := setupGatedClusterOrder("launch-failed")
				setCSIDriverReady(co, metav1.ConditionFalse,
					v1alpha1.ClusterOrderReasonCSIDriverInstallFailed,
					"Failed to launch the CSI install job: template osac-install-cluster-csi not found")

				triggered := reconcileGated(nn, true)

				cond := expectStorageHeld(co, triggered, v1alpha1.ClusterOrderReasonCSIDriverInstallFailed)
				Expect(cond.Message).To(Equal(
					"CSI driver install failed: Failed to launch the CSI install job: template osac-install-cluster-csi not found"))
				Expect(cond.Message).NotTo(ContainSubstring("status.csiInstallJobs"))
			})

			It("launches the storage job when CSIDriverReady is True", func() {
				nn, co := setupGatedClusterOrder("ready")
				setCSIDriverReady(co, metav1.ConditionTrue,
					v1alpha1.ClusterOrderReasonCSIDriverInstalled, "CSI driver installed")

				triggered := reconcileGated(nn, true)

				expectStorageLaunched(co, triggered)
			})

			It("launches the storage job on the Tenant requeue once CSIDriverReady turns True", func() {
				nn, co := setupGatedClusterOrder("turns-true")

				triggered := reconcileGated(nn, true)
				expectStorageHeld(co, triggered, "CSIDriverInstallPending")

				setCSIDriverReady(co, metav1.ConditionTrue,
					v1alpha1.ClusterOrderReasonCSIDriverInstalled, "CSI driver installed")
				r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
				updatedCO := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				Expect(r.mapClusterOrderToTenant(ctx, updatedCO)).To(ConsistOf(
					reconcile.Request{NamespacedName: nn}))

				waitForCachedTenantFinalizer(nn)
				triggered = reconcileGated(nn, true)

				expectStorageLaunched(co, triggered)
			})

			It("keeps a newer CSIDriverReady when holding on a stale ClusterOrder", func() {
				nn, co := setupGatedClusterOrder("stale")
				setCSIDriverReady(co, metav1.ConditionTrue,
					v1alpha1.ClusterOrderReasonCSIDriverInstalled, "CSI driver installed")

				clusterProvider, triggered := newRecordingProvider()
				r := newCaaSTierReconciler(clusterProvider)
				r.CSIInstallEnabled = true
				r.Client = &staleCSIDriverReadyClient{Client: r.Client}
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				Expect(err).NotTo(HaveOccurred())

				expectStorageHeld(co, triggered, "CSIDriverInstallPending")
				updatedCO := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				cond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
					string(v1alpha1.ClusterOrderConditionCSIDriverReady))
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionTrue))
				Expect(cond.Reason).To(Equal(v1alpha1.ClusterOrderReasonCSIDriverInstalled))
			})

			It("keeps CSIDriverReady written between the read and the held-status patch", func() {
				nn, co := setupGatedClusterOrder("race")

				clusterProvider, triggered := newRecordingProvider()
				r := newCaaSTierReconciler(clusterProvider)
				r.CSIInstallEnabled = true
				r.Client = &racingCSIDriverReadyClient{Client: r.Client}
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				Expect(err).NotTo(HaveOccurred())

				Expect(*triggered).NotTo(ContainElement("ClusterOrder"))
				updatedCO := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				cond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
					string(v1alpha1.ClusterOrderConditionCSIDriverReady))
				Expect(cond).NotTo(BeNil(), "the held-status patch must not drop a newer CSIDriverReady")
				Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			})

			It("replaces a CSI-held reason once the gate opens and the storage job starts", func() {
				nn, co := setupGatedClusterOrder("reopened")
				setCSIDriverReady(co, metav1.ConditionFalse,
					v1alpha1.ClusterOrderReasonCSIDriverInstallFailed, "AAP job 42 failed")
				triggered := reconcileGated(nn, true)
				expectStorageHeld(co, triggered, v1alpha1.ClusterOrderReasonCSIDriverInstallFailed)

				setCSIDriverReady(co, metav1.ConditionTrue,
					v1alpha1.ClusterOrderReasonCSIDriverInstalled, "CSI driver installed")
				waitForCachedTenantFinalizer(nn)
				triggered = reconcileGated(nn, true)

				expectStorageLaunched(co, triggered)
				updatedCO := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				cond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
					string(v1alpha1.ClusterOrderConditionClusterStorageReady))
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal("ClusterStorageProvisioning"))

				tenant := &v1alpha1.Tenant{}
				Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
				Expect(tenant.Status.ClusterStorage).To(ContainElement(SatisfyAll(
					HaveField("ClusterName", co.Name),
					HaveField("Reason", "ClusterStorageProvisioning"))),
					"the Tenant summary must match the ClusterOrder's cleared reason")
			})

			It("keeps a CSI-held reason when a teardown writes storage status", func() {
				_, co := setupGatedClusterOrder("teardown")
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
				co.SetStatusCondition(string(v1alpha1.ClusterOrderConditionClusterStorageReady),
					metav1.ConditionFalse, "CSI driver install failed: AAP job 42 failed",
					v1alpha1.ClusterOrderReasonCSIDriverInstallFailed)
				Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

				r := newCaaSTierReconciler(&mockProvisioningProvider{name: "caas-mock"})
				r.Client = k8sClient
				r.APIReader = k8sClient
				Expect(r.patchClusterOrderStorageStatus(ctx, client.ObjectKeyFromObject(co), co.Status)).To(Succeed())

				updatedCO := &v1alpha1.ClusterOrder{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				cond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
					string(v1alpha1.ClusterOrderConditionClusterStorageReady))
				Expect(cond).NotTo(BeNil())
				Expect(cond.Reason).To(Equal(v1alpha1.ClusterOrderReasonCSIDriverInstallFailed),
					"a teardown status write must not report that provisioning started")
			})

			It("launches the storage job without CSIDriverReady when CSI install is disabled", func() {
				nn, co := setupGatedClusterOrder("disabled")

				triggered := reconcileGated(nn, false)

				expectStorageLaunched(co, triggered)
			})
		})
	})

	Context("CaaS: LVMS tier exclusion", func() {
		// The local/lvms tier keeps its StorageClass on the VMaaS target only:
		// the operator must drop it from the CaaS tier list (provisioning and
		// teardown) and from the guest readiness expectation, so a guest never
		// waits for — or is marked ready by — a tier that is intentionally
		// absent (LVMS device auto-claiming conflicts with network-attached
		// volumes sharing the guest nodes).

		configureLvmsTierClients := func(r *StorageReconciler, tiers ...*privatev1.StorageTier) {
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{Items: tiers}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-lvms":
						return newTestStorageBackendGetResponse("lvms"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			}
		}

		// waitForCachedLvmsFixtures blocks until the manager cache — which
		// Reconcile reads through — observes the fixtures written with
		// k8sClient: the ClusterOrder's phase and ClusterReference, the
		// tenant, and, when the test has a HostedControlPlane, its
		// KubeconfigSecretRef and the kubeconfig Secret. Without the barrier
		// the first reconcile can run on a stale cache, skip the ClusterOrder
		// and fail the test's dispatch or condition assertions.
		waitForCachedLvmsFixtures := func(
			co *v1alpha1.ClusterOrder,
			tenant types.NamespacedName,
			hcp *hypershiftv1beta1.HostedControlPlane,
			secret *corev1.Secret,
		) {
			Eventually(func(g Gomega) {
				if hcp != nil {
					cachedHCP := &hypershiftv1beta1.HostedControlPlane{}
					g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(hcp), cachedHCP)).To(Succeed())
					g.Expect(cachedHCP.Status.KubeConfig).NotTo(BeNil())
				}
				if secret != nil {
					cachedSecret := &corev1.Secret{}
					g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(secret), cachedSecret)).To(Succeed())
				}
				latest := &v1alpha1.ClusterOrder{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), latest)).To(Succeed())
				cached := &v1alpha1.ClusterOrder{}
				g.Expect(indexedClient.Get(ctx, client.ObjectKeyFromObject(co), cached)).To(Succeed())
				g.Expect(cached.Status.Phase).To(Equal(latest.Status.Phase))
				g.Expect(cached.Status.ClusterReference).To(Equal(latest.Status.ClusterReference))
				cachedTenant := &v1alpha1.Tenant{}
				g.Expect(indexedClient.Get(ctx, tenant, cachedTenant)).To(Succeed())
			}, cacheSyncTimeout, cacheSyncInterval).Should(Succeed())
		}

		It("should mark ClusterStorageReady=True without dispatching when every OSAC tier is CaaS-excluded", func() {
			tenantName := "caas-lvms-only"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			// The VMaaS target keeps the local tier: Stage 2 must resolve it
			// before CaaS provisioning runs.
			createLabeledStorageClass(ctx, tenantName+"-local-sc", tenantName, "local")

			co := newClusterOrder("caas-lvms-only-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed()) })

			co.Status.Phase = v1alpha1.ClusterOrderPhaseReady
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			triggers := 0
			clusterProvider := &mockProvisioningProvider{
				name: "caas-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					triggers++
					return &provisioning.ProvisionResult{
						JobID:        "mock-job",
						InitialState: v1alpha1.JobStatePending,
						Message:      "triggered",
					}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval, provisioning.DefaultMaxJobHistory,
			)
			configureLvmsTierClients(r, newTestStorageTier("local", "backend-lvms"))

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			waitForCachedLvmsFixtures(co, nn, nil, nil)
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(triggers).To(BeZero(),
				"no CaaS provisioning job may be dispatched when every tier is excluded from the CaaS target")

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.IsStatusConditionTrue(
				string(v1alpha1.ClusterOrderConditionClusterStorageReady))).To(BeTrue(),
				"ClusterStorageReady must be True immediately: nothing is expected on the guest")
			cond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionClusterStorageReady))
			Expect(cond).NotTo(BeNil())
			Expect(cond.Reason).To(Equal("NoProvisionableTiers"))
			Expect(updatedCO.Finalizers).NotTo(ContainElement(clusterStorageFinalizer))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			// updateTenantClusterStorage records readiness, not the
			// condition reason: the NoProvisionableTiers reason is asserted
			// on the ClusterOrder condition above.
			Expect(tenant.Status.ClusterStorage).To(ContainElement(v1alpha1.ClusterStorageStatus{
				ClusterName: co.Name,
				Ready:       true,
				Reason:      v1alpha1.TenantReasonFound,
			}))
		})

		It("keeps CSIDriverReady written between the read and the NoProvisionableTiers patch", func() {
			tenantName := "caas-lvms-race"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			createLabeledStorageClass(ctx, tenantName+"-local-sc", tenantName, "local")

			co := newClusterOrder("caas-lvms-race-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed()) })

			co.Status.Phase = v1alpha1.ClusterOrderPhaseReady
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, &mockProvisioningProvider{name: "caas-mock"}, pollInterval, provisioning.DefaultMaxJobHistory,
			)
			configureLvmsTierClients(r, newTestStorageTier("local", "backend-lvms"))
			r.Client = &racingCSIDriverReadyClient{Client: r.Client}

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			waitForCachedLvmsFixtures(co, nn, nil, nil)
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			storageCond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionClusterStorageReady))
			Expect(storageCond).NotTo(BeNil())
			Expect(storageCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(storageCond.Reason).To(Equal(clusterStorageReasonNoProvisionableTiers))
			csiCond := apimeta.FindStatusCondition(updatedCO.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionCSIDriverReady))
			Expect(csiCond).NotTo(BeNil(), "the NoProvisionableTiers patch must not drop a newer CSIDriverReady")
			Expect(csiCond.Status).To(Equal(metav1.ConditionTrue))
		})

		It("should exclude the local/lvms tier from the CaaS provisioning tier list", func() {
			tenantName := "caas-lvms-filter"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			createLabeledStorageClass(ctx, tenantName+"-local-sc", tenantName, "local")
			createLabeledStorageClass(ctx, tenantName+"-block-sc", tenantName, "block")

			// HyperShift convention: HCP namespace = {HC-namespace}-{HC-name}
			const hcNamespace = "clusters-caas-lvms"
			const hcName = "hcp-caas-lvms"
			const hcpNamespace = hcNamespace + "-" + hcName
			for _, nsName := range []string{hcNamespace, hcpNamespace} {
				ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}}
				if err := k8sClient.Create(ctx, ns); err != nil {
					Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
				}
				DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, ns))).To(Succeed()) })
			}

			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "admin-kubeconfig-caas-lvms",
					Namespace: hcpNamespace,
				},
				Data: map[string][]byte{
					"kubeconfig": []byte("apiVersion: v1\nclusters: []\n"),
				},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secret))).To(Succeed()) })

			hcp := &hypershiftv1beta1.HostedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      hcName,
					Namespace: hcpNamespace,
				},
			}
			Expect(k8sClient.Create(ctx, hcp)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, hcp))).To(Succeed()) })
			hcp.Status.KubeConfig = &hypershiftv1beta1.KubeconfigSecretRef{
				Name: secret.Name,
				Key:  "kubeconfig",
			}
			Expect(k8sClient.Status().Update(ctx, hcp)).To(Succeed())

			co := newClusterOrder("caas-lvms-filter-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed()) })
			co.Status.Phase = v1alpha1.ClusterOrderPhaseReady
			co.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: hcName,
			}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			var captured []provisioning.TierDefinition
			clusterProvider := &mockProvisioningProvider{
				name: "caas-mock",
				triggerProvisionFunc: func(ctx context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					captured = provisioning.StorageTierDefinitionsFromContext(ctx)
					return &provisioning.ProvisionResult{
						JobID:        "mock-job",
						InitialState: v1alpha1.JobStatePending,
						Message:      "triggered",
					}, nil
				},
				getProvisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					// Keep the job non-terminal so the reconcile returns with a
					// requeue instead of reaching the post-provision
					// StorageClass discovery against the junk kubeconfig.
					return provisioning.ProvisionStatus{
						JobID:   jobID,
						State:   v1alpha1.JobStateRunning,
						Message: "running",
					}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval, provisioning.DefaultMaxJobHistory,
			)
			configureLvmsTierClients(r,
				newTestStorageTier("local", "backend-lvms"),
				newTestStorageTier("block", "backend-vast"),
			)

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			waitForCachedLvmsFixtures(co, nn, hcp, secret)
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(captured).To(HaveLen(1),
				"only the vast tier may be dispatched to the CaaS guest")
			Expect(captured[0].Name).To(Equal("block"))
			Expect(captured[0].Provider).To(Equal("vast"))

			updatedCO := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
			Expect(updatedCO.Finalizers).To(ContainElement(clusterStorageFinalizer),
				"the dispatch path must have run for the filtered tier list")
		})

		It("should skip the CaaS deprovisioning job and remove the finalizer when every tier is CaaS-excluded", func() {
			tenantName := "caas-lvms-teardown"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)

			// HyperShift convention: HCP namespace = {HC-namespace}-{HC-name}
			const hcNamespace = "clusters-caas-lvms-tdel"
			const hcName = "hcp-caas-lvms-tdel"
			const hcpNamespace = hcNamespace + "-" + hcName
			for _, nsName := range []string{hcNamespace, hcpNamespace} {
				ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}}
				if err := k8sClient.Create(ctx, ns); err != nil {
					Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
				}
				DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, ns))).To(Succeed()) })
			}

			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "admin-kubeconfig-caas-lvms-tdel",
					Namespace: hcpNamespace,
				},
				Data: map[string][]byte{
					"kubeconfig": []byte("apiVersion: v1\nclusters: []\n"),
				},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secret))).To(Succeed()) })

			hcp := &hypershiftv1beta1.HostedControlPlane{
				ObjectMeta: metav1.ObjectMeta{
					Name:      hcName,
					Namespace: hcpNamespace,
				},
			}
			Expect(k8sClient.Create(ctx, hcp)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, hcp))).To(Succeed()) })
			hcp.Status.KubeConfig = &hypershiftv1beta1.KubeconfigSecretRef{
				Name: secret.Name,
				Key:  "kubeconfig",
			}
			Expect(k8sClient.Status().Update(ctx, hcp)).To(Succeed())

			deprovisions := 0
			clusterProvider := &mockProvisioningProvider{
				name: "caas-mock",
				triggerDeprovisionFunc: func(context.Context, client.Object, []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovisions++
					return &provisioning.DeprovisionResult{
						Action:                 provisioning.DeprovisionTriggered,
						JobID:                  "mock-deprovision",
						BlockDeletionOnFailure: true,
					}, nil
				},
			}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval, provisioning.DefaultMaxJobHistory,
			)
			configureLvmsTierClients(r, newTestStorageTier("local", "backend-lvms"))
			fakeRecorder := events.NewFakeRecorder(100)
			r.Recorder = fakeRecorder

			co := newClusterOrder("caas-lvms-tdel-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed())
			})
			co.Status.ClusterReference = &v1alpha1.ClusterOrderClusterReferenceType{
				Namespace:         hcNamespace,
				HostedClusterName: hcName,
			}
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			// Wait for the cache to observe the kubeconfig and ClusterReference
			// before the deletion, so the teardown reconcile takes the
			// NoProvisionableTiers skip branch rather than the
			// HostedControlPlane-not-found one.
			waitForCachedLvmsFixtures(co, types.NamespacedName{Name: tenantName, Namespace: testNamespace}, hcp, secret)

			// Delete the ClusterOrder — the finalizer blocks deletion until
			// handleCaaSDelete removes it.
			Expect(k8sClient.Delete(ctx, co)).To(Succeed())

			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())

				updatedCO := &v1alpha1.ClusterOrder{}
				err = k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)
				g.Expect(client.IgnoreNotFound(err)).To(Succeed())
				if err == nil {
					g.Expect(updatedCO.Finalizers).NotTo(ContainElement(clusterStorageFinalizer),
						"the cluster-storage finalizer must be removed without a deprovisioning job")
				}
			}).Should(Succeed())

			Expect(deprovisions).To(BeZero(),
				"no CaaS deprovisioning job may be dispatched when every tier is excluded from the CaaS target")
			Expect(drainEvents(fakeRecorder)).To(ContainElement(ContainSubstring("NoProvisionableTiers")))
		})
	})

	Context("CaaS: VMaaS regression", func() {
		It("should not affect VMaaS provisioning when CaaS ClusterOrders exist", func() {
			tenantName := "caas-vmaas-regression"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)
			createHubSecret(ctx, tenantName, secretsNamespace)
			createLabeledStorageClass(ctx, tenantName+"-vmaas-sc", tenantName, "default")

			// Create a CaaS ClusterOrder for the same tenant
			co := newClusterOrder("caas-regression-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed()) })

			tenant := &v1alpha1.Tenant{}
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			tenant.Status.ClusterStorage = []v1alpha1.ClusterStorageStatus{{
				ClusterName: co.Name,
				Ready:       true,
				Reason:      v1alpha1.TenantReasonFound,
			}}
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			co.Status.Phase = v1alpha1.ClusterOrderPhaseReady
			Expect(k8sClient.Status().Update(ctx, co)).To(Succeed())

			// No cluster provider: VMaaS-only setup with CaaS ClusterOrder present
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// VMaaS StorageClass should still be resolved on the Tenant
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageClasses).To(HaveLen(1))
			Expect(tenant.Status.StorageClasses[0].Name).To(Equal(tenantName + "-vmaas-sc"))
			Expect(tenant.Status.ClusterStorage).To(ConsistOf(
				v1alpha1.ClusterStorageStatus{
					ClusterName: co.Name,
					Ready:       true,
					Reason:      v1alpha1.TenantReasonFound,
				},
				v1alpha1.ClusterStorageStatus{
					ClusterName: string(mcmanager.LocalCluster),
					Ready:       true,
					Reason:      v1alpha1.TenantReasonFound,
				},
			))

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue))
		})
	})

	Context("CaaS: cluster deletion without storage provider (OSAC-4340)", func() {
		// These tests verify that CaaS cluster deletion (finalizer removal)
		// works independently of:
		//   1. ClusterStorageProvider being configured
		//   2. Stage 1 (handleBackendReadiness) returning stop=true
		//
		// The watch engagement options (WithEngageWithLocalCluster/
		// WithEngageWithProviderClusters) on the ClusterOrder Watches call
		// keep ClusterOrder watches on the local cluster; cross-cluster
		// StorageClass MultiClusterWatch delivery is exercised in the
		// "Remote cluster StorageClass target selection" dual-envtest spec.
		// The functional tests below verify the CaaS deletion behavior:
		// once a reconcile is triggered, CaaS deletion runs regardless of
		// provider or Stage 1 state.

		It("should remove the cluster-storage finalizer from a deleting ClusterOrder when no ClusterStorageProvider is configured", func() {
			tenantName := "caas-delete-no-provider"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)

			// No backends, no providers: the environment has no storage infrastructure configured.
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			// Create a ClusterOrder with the cluster-storage finalizer already present
			// (as if a previous reconcile with a provider had added it).
			co := newClusterOrder("caas-del-no-prov-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed())
			})

			// Verify the finalizer is present
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
			Expect(co.Finalizers).To(ContainElement(clusterStorageFinalizer))

			// Delete the ClusterOrder — the finalizer should block deletion
			Expect(k8sClient.Delete(ctx, co)).To(Succeed())

			// Reconcile the Tenant: handleCaaSDelete should process the
			// deleting ClusterOrder even without a ClusterStorageProvider.
			// The HCP does not exist (kubeconfig==nil), so cleanup is skipped
			// and the finalizer is removed immediately.
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())

				updatedCO := &v1alpha1.ClusterOrder{}
				err = k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)
				g.Expect(client.IgnoreNotFound(err)).To(Succeed())
				if err == nil {
					g.Expect(updatedCO.Finalizers).NotTo(ContainElement(clusterStorageFinalizer),
						"cluster-storage finalizer should be removed even without a ClusterStorageProvider")
				}
			}).Should(Succeed())
		})

		It("should remove the cluster-storage finalizer during Tenant deletion when no ClusterStorageProvider is configured", func() {
			tenantName := "caas-tdel-no-provider"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)

			// No backends, no providers.
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)

			// First reconcile: adds the storage finalizer to the Tenant
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			// Create a ClusterOrder with the cluster-storage finalizer
			co := newClusterOrder("caas-tdel-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed())
			})

			// Delete the Tenant — handleDelete should clean up CaaS finalizers
			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())

				// ClusterOrder's cluster-storage finalizer should be removed
				updatedCO := &v1alpha1.ClusterOrder{}
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)).To(Succeed())
				g.Expect(updatedCO.Finalizers).NotTo(ContainElement(clusterStorageFinalizer),
					"cluster-storage finalizer should be removed from ClusterOrder during Tenant deletion")
			}).Should(Succeed())
		})

		It("should remove the cluster-storage finalizer even when Stage 1 returns stop=true (backend registered, no AAP)", func() {
			tenantName := "caas-del-stage1-stop"
			createReadyTenantForStorage(ctx, tenantName, testNamespace)

			// Backend registered but no AAP provider: Stage 1 (handleBackendReadiness)
			// returns stop=true at the "backend registered but no AAP" branch.
			// Before the OSAC-4340 fix, handleCaaSDelete was called AFTER Stage 1,
			// so it was never reached. Now it runs before Stage 1.
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval, provisioning.DefaultMaxJobHistory,
			)
			r.BackendsClient = registeredBackendsClient(1)

			// Create a ClusterOrder with the cluster-storage finalizer
			co := newClusterOrder("caas-del-s1stop-co", testNamespace, map[string]string{
				osacTenantKey: tenantName,
			})
			controllerutil.AddFinalizer(co, clusterStorageFinalizer)
			Expect(k8sClient.Create(ctx, co)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, co))).To(Succeed())
			})

			// Verify the finalizer is present
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), co)).To(Succeed())
			Expect(co.Finalizers).To(ContainElement(clusterStorageFinalizer))

			// Delete the ClusterOrder
			Expect(k8sClient.Delete(ctx, co)).To(Succeed())

			// Reconcile: Stage 1 will return stop=true (backend registered,
			// no AAP), but handleCaaSDelete runs before Stage 1 so the
			// finalizer is removed regardless.
			nn := types.NamespacedName{Name: tenantName, Namespace: testNamespace}
			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())

				updatedCO := &v1alpha1.ClusterOrder{}
				err = k8sClient.Get(ctx, client.ObjectKeyFromObject(co), updatedCO)
				g.Expect(client.IgnoreNotFound(err)).To(Succeed())
				if err == nil {
					g.Expect(updatedCO.Finalizers).NotTo(ContainElement(clusterStorageFinalizer),
						"cluster-storage finalizer should be removed even when Stage 1 returns stop=true")
				}
			}).Should(Succeed())
		})
	})

	Context("CSP-managed storage (pure cspManaged flow)", func() {
		It("should set StorageReady=True, clear stale OSAC status/conditions, and trigger zero AAP jobs when all csp-managed StorageClasses exist", func() {
			name := "csp-pure-all-exist"
			createReadyTenantForStorage(ctx, name, testNamespace)

			// Pre-populate stale OSAC-managed conditions and status fields to verify
			// pure-CSP reconciliation removes them while preserving NamespaceReady.
			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			tenant.SetStatusCondition(v1alpha1.TenantConditionNamespaceReady,
				metav1.ConditionTrue, v1alpha1.TenantReasonFound, "namespace ready")
			tenant.SetStatusCondition(v1alpha1.TenantConditionStorageBackendReady,
				metav1.ConditionFalse, "TierResolutionFailed", "stale backend condition")
			tenant.SetStatusCondition(v1alpha1.TenantConditionClusterStorageReady,
				metav1.ConditionFalse, v1alpha1.TenantReasonNotFound, "stale cluster condition")
			tenant.Status.StorageBackends = []v1alpha1.StorageBackendStatus{{
				Name: "stale-backend", Provider: "vast", Ready: false,
			}}
			tenant.Status.ClusterStorage = []v1alpha1.ClusterStorageStatus{{
				ClusterName: "", Ready: false, Reason: v1alpha1.TenantReasonNotFound,
			}}
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			createLabeledStorageClass(ctx, "csp-pure-gold-sc", cspManagedTenantValue, "csp-pure-gold")
			createLabeledStorageClass(ctx, "csp-pure-silver-sc", cspManagedTenantValue, "csp-pure-silver")
			waitForStorageClassInCache("csp-pure-gold-sc")
			waitForStorageClassInCache("csp-pure-silver-sc")

			backendTriggers := 0
			clusterTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					backendTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected-be", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					clusterTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected-cs", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-pure-silver", "backend-csp"),
							newTestStorageTier("csp-pure-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: func(context.Context, *privatev1.StorageBackendsListRequest, ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
					return privatev1.StorageBackendsListResponse_builder{
						Total: 1,
						Items: []*privatev1.StorageBackend{
							privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "aws-ebs",
									CspManaged: true,
								}.Build(),
							}.Build(),
						},
					}.Build(), nil
				},
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					if in.GetId() == "backend-csp" {
						return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			}

			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cspCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-pure-gold": StorageClass "csp-pure-gold-sc" (csp-managed)`))
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-pure-silver": StorageClass "csp-pure-silver-sc" (csp-managed)`))

			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)).To(BeNil())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)).To(BeNil())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionNamespaceReady)).NotTo(BeNil(),
				"non-storage conditions must be preserved")
			Expect(tenant.Status.StorageBackends).To(BeEmpty())
			Expect(tenant.Status.ClusterStorage).To(BeEmpty())

			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-pure-gold-sc", Tier: "csp-pure-gold"},
				{Name: "csp-pure-silver-sc", Tier: "csp-pure-silver"},
			}))
			Expect(backendTriggers).To(BeZero())
			Expect(clusterTriggers).To(BeZero())

			By("keeping StorageReady=True (one-time transition) while refreshing status.storageClasses if a tier lacks a StorageClass after initial onboarding")
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-pure-gold", "backend-csp"),
							newTestStorageTier("csp-pure-unprovisioned", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			res, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cspCondAfter := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCondAfter).NotTo(BeNil())
			Expect(cspCondAfter.Status).To(Equal(metav1.ConditionTrue),
				"StorageReady is a one-time transition and must remain True once completed")
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-pure-gold-sc", Tier: "csp-pure-gold"},
			}), "status.storageClasses must refresh to reflect currently resolved CSP tiers")
		})

		It("should set StorageReady=False with NotFound and emit MissingStorageTier events when 1-of-2 or 0-of-2 csp-managed StorageClasses are missing", func() {
			By("0-of-2 missing case")
			nameZero := "csp-pure-missing-all"
			createReadyTenantForStorage(ctx, nameZero, testNamespace)

			fakeRecorder := events.NewFakeRecorder(100)
			backendTriggers := 0
			clusterTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					backendTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					clusterTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-miss-gold", "backend-csp"),
							newTestStorageTier("csp-miss-silver", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nnZero := types.NamespacedName{Name: nameZero, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nnZero))
			Expect(err).NotTo(HaveOccurred())

			tenantZero := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnZero, tenantZero)).To(Succeed())
			cspCond := tenantZero.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-miss-gold" has no StorageClass`))
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-miss-silver" has no StorageClass`))
			Expect(tenantZero.Status.StorageClasses).To(BeNil())
			Expect(tenantZero.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)).To(BeNil())
			Expect(tenantZero.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)).To(BeNil())

			var zeroEvents []string
			for len(fakeRecorder.Events) > 0 {
				zeroEvents = append(zeroEvents, <-fakeRecorder.Events)
			}
			Expect(zeroEvents).To(HaveLen(2))
			Expect(zeroEvents[0]).To(ContainSubstring(eventReasonMissingStorageTier))
			Expect(zeroEvents[0]).To(ContainSubstring(`tier "csp-miss-gold" has no StorageClass`))
			Expect(zeroEvents[1]).To(ContainSubstring(eventReasonMissingStorageTier))
			Expect(zeroEvents[1]).To(ContainSubstring(`tier "csp-miss-silver" has no StorageClass`))

			By("1-of-2 partial missing case")
			createLabeledStorageClass(ctx, "csp-miss-gold-sc", cspManagedTenantValue, "csp-miss-gold")
			waitForStorageClassInCache("csp-miss-gold-sc")

			namePartial := "csp-pure-missing-one"
			createReadyTenantForStorage(ctx, namePartial, testNamespace)
			nnPartial := types.NamespacedName{Name: namePartial, Namespace: testNamespace}

			_, err = r.Reconcile(ctx, storageReconcileRequest(nnPartial))
			Expect(err).NotTo(HaveOccurred())

			tenantPartial := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnPartial, tenantPartial)).To(Succeed())
			cspCondPartial := tenantPartial.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCondPartial).NotTo(BeNil())
			Expect(cspCondPartial.Status).To(Equal(metav1.ConditionFalse))
			Expect(cspCondPartial.Reason).To(Equal(v1alpha1.TenantReasonNotFound))
			Expect(cspCondPartial.Message).To(ContainSubstring(`tier "csp-miss-gold": StorageClass "csp-miss-gold-sc" (csp-managed)`))
			Expect(cspCondPartial.Message).To(ContainSubstring(`tier "csp-miss-silver" has no StorageClass`))
			Expect(tenantPartial.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-miss-gold-sc", Tier: "csp-miss-gold"},
			}))
			Expect(tenantPartial.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)).To(BeNil())
			Expect(tenantPartial.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)).To(BeNil())
			Expect(backendTriggers).To(BeZero())
			Expect(clusterTriggers).To(BeZero())

			var partialEvents []string
			for len(fakeRecorder.Events) > 0 {
				partialEvents = append(partialEvents, <-fakeRecorder.Events)
			}
			Expect(partialEvents).To(HaveLen(1))
			Expect(partialEvents[0]).To(ContainSubstring(eventReasonMissingStorageTier))
			Expect(partialEvents[0]).To(ContainSubstring(`tier "csp-miss-silver" has no StorageClass`))
		})

		It("should set StorageReady=False with MultipleFound and emit DuplicateStorageClass event without MissingStorageTier when duplicate csp-managed SCs exist", func() {
			name := "csp-pure-duplicate-sc"
			createReadyTenantForStorage(ctx, name, testNamespace)

			createLabeledStorageClass(ctx, "csp-dup-gold-sc-1", cspManagedTenantValue, "csp-dup-gold")
			createLabeledStorageClass(ctx, "csp-dup-gold-sc-2", cspManagedTenantValue, "csp-dup-gold")
			waitForStorageClassInCache("csp-dup-gold-sc-1")
			waitForStorageClassInCache("csp-dup-gold-sc-2")

			fakeRecorder := events.NewFakeRecorder(100)
			backendTriggers := 0
			clusterTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					backendTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					clusterTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-dup-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cspCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonMultipleFound))
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-dup-gold": multiple csp-managed StorageClasses`))
			Expect(tenant.Status.StorageClasses).To(BeNil())
			Expect(backendTriggers).To(BeZero())
			Expect(clusterTriggers).To(BeZero())

			var recordedEvents []string
			for len(fakeRecorder.Events) > 0 {
				recordedEvents = append(recordedEvents, <-fakeRecorder.Events)
			}
			Expect(recordedEvents).To(HaveLen(1))
			Expect(recordedEvents[0]).To(ContainSubstring(eventReasonDuplicateStorageClass))
			Expect(recordedEvents[0]).NotTo(ContainSubstring(eventReasonMissingStorageTier))
		})

		It("should set StorageReady=False with NotFound when one csp-managed tier has duplicate StorageClasses and another is missing", func() {
			name := "csp-pure-dup-and-missing"
			createReadyTenantForStorage(ctx, name, testNamespace)

			createLabeledStorageClass(ctx, "csp-combo-dup-sc-1", cspManagedTenantValue, "csp-combo-dup")
			createLabeledStorageClass(ctx, "csp-combo-dup-sc-2", cspManagedTenantValue, "csp-combo-dup")
			waitForStorageClassInCache("csp-combo-dup-sc-1")
			waitForStorageClassInCache("csp-combo-dup-sc-2")

			fakeRecorder := events.NewFakeRecorder(100)
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.Recorder = fakeRecorder
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-combo-dup", "backend-csp"),
							newTestStorageTier("csp-combo-missing", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cspCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound),
				"MultipleFound applies only when len(missing) == 0; combined duplicate + missing must report NotFound")
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-combo-dup": multiple csp-managed StorageClasses`))
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-combo-missing" has no StorageClass`))
			Expect(cspCond.Message).NotTo(ContainSubstring(`tier "csp-combo-dup" has no StorageClass`))

			var recordedEvents []string
			for len(fakeRecorder.Events) > 0 {
				recordedEvents = append(recordedEvents, <-fakeRecorder.Events)
			}
			Expect(recordedEvents).To(HaveLen(2))
			Expect(recordedEvents[0]).To(ContainSubstring(eventReasonDuplicateStorageClass))
			Expect(recordedEvents[0]).To(ContainSubstring(`tier "csp-combo-dup": multiple csp-managed StorageClasses [csp-combo-dup-sc-1, csp-combo-dup-sc-2]`))
			Expect(recordedEvents[1]).To(ContainSubstring(eventReasonMissingStorageTier))
			Expect(recordedEvents[1]).To(ContainSubstring(`tier "csp-combo-missing" has no StorageClass`))
		})

		It("should ignore csp-managed StorageClasses whose tier is not in the configured cspTiers list and give cspResolved precedence in mergeResolvedStorageClasses on tier collision", func() {
			name := "csp-pure-ignore-unconfigured-tier"
			createReadyTenantForStorage(ctx, name, testNamespace)

			createLabeledStorageClass(ctx, "csp-cfg-gold-sc", cspManagedTenantValue, "csp-cfg-gold")
			createLabeledStorageClass(ctx, "csp-uncfg-extra-sc", cspManagedTenantValue, "csp-uncfg-extra")
			waitForStorageClassInCache("csp-cfg-gold-sc")
			waitForStorageClassInCache("csp-uncfg-extra-sc")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-cfg-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cspCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cspCond.Message).NotTo(ContainSubstring("csp-uncfg-extra"))
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-cfg-gold-sc", Tier: "csp-cfg-gold"},
			}))

			// Verify mergeResolvedStorageClasses deduplicates overlapping Tier names with cspResolved taking precedence.
			merged := mergeResolvedStorageClasses(
				[]v1alpha1.ResolvedStorageClass{
					{Name: "csp-shared-sc", Tier: "shared"},
					{Name: "csp-gold-sc", Tier: "gold"},
				},
				[]v1alpha1.ResolvedStorageClass{
					{Name: "osac-shared-sc", Tier: "shared"},
					{Name: "osac-fast-sc", Tier: "fast"},
				},
			)
			Expect(merged).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "osac-fast-sc", Tier: "fast"},
				{Name: "csp-gold-sc", Tier: "gold"},
				{Name: "csp-shared-sc", Tier: "shared"},
			}))
			Expect(mergeResolvedStorageClasses(nil, nil)).To(BeNil())
		})

		It("should fan out mapStorageClassToTenant across all Tenants in r.tenantNamespace for osac.openshift.io/tenant=csp-managed", func() {
			fanoutNS := "csp-fanout-ns"
			otherNS := "csp-other-ns"
			for _, nsName := range []string{fanoutNS, otherNS} {
				ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: nsName}}
				if err := k8sClient.Create(ctx, ns); err != nil {
					Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
				}
			}

			createReadyTenantForStorage(ctx, "fanout-tenant-1", fanoutNS)
			createReadyTenantForStorage(ctx, "fanout-tenant-2", fanoutNS)
			createReadyTenantForStorage(ctx, "other-ns-tenant", otherNS)

			r := NewStorageReconciler(
				testMcManager, fanoutNS, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient

			sc := &storagev1.StorageClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: "csp-fanout-sc",
					Labels: map[string]string{
						osacTenantKey:        cspManagedTenantValue,
						osacStorageTierLabel: "csp-fanout-tier",
					},
				},
				Provisioner: "kubernetes.io/no-provisioner",
			}

			requests := r.mapStorageClassToTenant(ctx, sc)
			Expect(requests).To(ConsistOf(
				reconcile.Request{NamespacedName: types.NamespacedName{Name: "fanout-tenant-1", Namespace: fanoutNS}},
				reconcile.Request{NamespacedName: types.NamespacedName{Name: "fanout-tenant-2", Namespace: fanoutNS}},
			))
		})

		It("should remove storage finalizer immediately on handleDelete without triggering deprovision jobs for pure-CSP and deleted-CSP-tier tenants", func() {
			deprovTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerDeprovisionFunc: func(context.Context, client.Object, []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovTriggers++
					return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "unexpected-be-del"}, nil
				},
			}
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerDeprovisionFunc: func(context.Context, client.Object, []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovTriggers++
					return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "unexpected-cs-del"}, nil
				},
			}

			By("pure cspManaged tenant deletion")
			namePure := "csp-delete-pure"
			createReadyTenantForStorage(ctx, namePure, testNamespace)
			createLabeledStorageClass(ctx, "csp-del-gold-sc", cspManagedTenantValue, "csp-del-gold")
			waitForStorageClassInCache("csp-del-gold-sc")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-del-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nnPure := types.NamespacedName{Name: namePure, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nnPure))
			Expect(err).NotTo(HaveOccurred())

			tenantPure := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnPure, tenantPure)).To(Succeed())
			Expect(tenantPure.Finalizers).To(ContainElement(storageFinalizer))

			Expect(k8sClient.Delete(ctx, tenantPure)).To(Succeed())
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnPure))
			Expect(err).NotTo(HaveOccurred())
			Expect(deprovTriggers).To(BeZero())

			err = k8sClient.Get(ctx, nnPure, tenantPure)
			if err == nil {
				Expect(tenantPure.Finalizers).NotTo(ContainElement(storageFinalizer))
			} else {
				Expect(client.IgnoreNotFound(err)).To(Succeed())
			}

			By("tenant deletion after cspManaged tiers were already deleted (0 tiers returned)")
			nameZeroTiers := "csp-delete-zero-tiers"
			createReadyTenantForStorage(ctx, nameZeroTiers, testNamespace)
			nnZeroTiers := types.NamespacedName{Name: nameZeroTiers, Namespace: testNamespace}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnZeroTiers))
			Expect(err).NotTo(HaveOccurred())

			// Now simulate all cspManaged tiers having been deleted before Tenant deletion.
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return &privatev1.StorageTiersListResponse{}, nil
				},
			}
			tenantZeroTiers := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnZeroTiers, tenantZeroTiers)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantZeroTiers)).To(Succeed())

			_, err = r.Reconcile(ctx, storageReconcileRequest(nnZeroTiers))
			Expect(err).NotTo(HaveOccurred())
			Expect(deprovTriggers).To(BeZero())

			err = k8sClient.Get(ctx, nnZeroTiers, tenantZeroTiers)
			if err == nil {
				Expect(tenantZeroTiers.Finalizers).NotTo(ContainElement(storageFinalizer))
			} else {
				Expect(client.IgnoreNotFound(err)).To(Succeed())
			}

			By("retaining storageFinalizer, preserving CaaS ClusterOrder finalizer, and emitting StorageTeardownBlocked when 0 OSAC tiers resolve but a hub Secret still exists")
			fakeRecorder := events.NewFakeRecorder(100)
			r.Recorder = fakeRecorder
			nameOSACBackendRemains := "csp-delete-osac-backend-remains"
			createReadyTenantForStorage(ctx, nameOSACBackendRemains, testNamespace)
			nnRemains := types.NamespacedName{Name: nameOSACBackendRemains, Namespace: testNamespace}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnRemains))
			Expect(err).NotTo(HaveOccurred())

			coRemains := newClusterOrder("co-remains-"+nameOSACBackendRemains, testNamespace, map[string]string{
				osacTenantKey: nameOSACBackendRemains,
			})
			controllerutil.AddFinalizer(coRemains, clusterStorageFinalizer)
			Expect(k8sClient.Create(ctx, coRemains)).To(Succeed())
			DeferCleanup(func() {
				updated := &v1alpha1.ClusterOrder{}
				if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(coRemains), updated); err == nil {
					if controllerutil.RemoveFinalizer(updated, clusterStorageFinalizer) {
						Expect(k8sClient.Update(ctx, updated)).To(Succeed())
					}
				}
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, coRemains))).To(Succeed())
			})
			waitForIndexedClientObject(coRemains)

			// Create a tenant hub Secret so hubSecretReady == true in handleBackendDeprovisioning,
			// exercising the !r.canProvisionOSACStorage(ctx) guard rather than the !hubSecretReady fallback.
			createHubSecret(ctx, nameOSACBackendRemains, secretsNamespace)

			// Simulate 0 tiers remaining, but an OSAC-managed backend (cspManaged: false) is still registered.
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: func(context.Context, *privatev1.StorageBackendsListRequest, ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
					return privatev1.StorageBackendsListResponse_builder{
						Total: 1,
						Items: []*privatev1.StorageBackend{
							privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "vast",
									CspManaged: false,
								}.Build(),
							}.Build(),
						},
					}.Build(), nil
				},
			}
			tenantRemains := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnRemains, tenantRemains)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantRemains)).To(Succeed())
			drainEvents(fakeRecorder)

			res, err := r.Reconcile(ctx, storageReconcileRequest(nnRemains))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(deprovTriggers).To(BeZero())
			Expect(k8sClient.Get(ctx, nnRemains, tenantRemains)).To(Succeed())
			Expect(tenantRemains.Finalizers).To(ContainElement(storageFinalizer))

			updatedCORemains := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(coRemains), updatedCORemains)).To(Succeed())
			Expect(updatedCORemains.Finalizers).To(ContainElement(clusterStorageFinalizer))

			Expect(drainEvents(fakeRecorder)).To(ContainElement(And(
				ContainSubstring("StorageTeardownBlocked"),
				ContainSubstring("hub Secret"),
				ContainSubstring("Restore the storage tier"),
			)))

			controllerutil.RemoveFinalizer(tenantRemains, storageFinalizer)
			Expect(k8sClient.Update(ctx, tenantRemains)).To(Succeed())

			By("retaining storageFinalizer when 0 OSAC tiers resolve but an OSAC-managed tenant StorageClass remains")
			nameManagedSC := "csp-delete-managed-sc-remains"
			createReadyTenantForStorage(ctx, nameManagedSC, testNamespace)
			nnManagedSC := types.NamespacedName{Name: nameManagedSC, Namespace: testNamespace}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnManagedSC))
			Expect(err).NotTo(HaveOccurred())
			createOSACManagedStorageClass(ctx, "osac-managed-sc-"+nameManagedSC, nameManagedSC, "osac-gold")
			waitForStorageClassInCache("osac-managed-sc-" + nameManagedSC)

			tenantManagedSC := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnManagedSC, tenantManagedSC)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantManagedSC)).To(Succeed())
			drainEvents(fakeRecorder)

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnManagedSC))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(deprovTriggers).To(BeZero())
			Expect(k8sClient.Get(ctx, nnManagedSC, tenantManagedSC)).To(Succeed())
			Expect(tenantManagedSC.Finalizers).To(ContainElement(storageFinalizer))
			Expect(drainEvents(fakeRecorder)).To(ContainElement(And(
				ContainSubstring("StorageTeardownBlocked"),
				ContainSubstring("1 OSAC-managed StorageClass(es)"),
			)))

			controllerutil.RemoveFinalizer(tenantManagedSC, storageFinalizer)
			Expect(k8sClient.Update(ctx, tenantManagedSC)).To(Succeed())

			By("retaining storageFinalizer when 0 OSAC tiers resolve but backend provision job history has no successful deprovision")
			nameJobHistory := "csp-delete-job-history-remains"
			createReadyTenantForStorage(ctx, nameJobHistory, testNamespace)
			nnJobHistory := types.NamespacedName{Name: nameJobHistory, Namespace: testNamespace}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnJobHistory))
			Expect(err).NotTo(HaveOccurred())

			tenantJobHistory := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnJobHistory, tenantJobHistory)).To(Succeed())
			tenantJobHistory.Status.StorageBackendJobs = []v1alpha1.JobStatus{{
				JobID:     "be-prov-done",
				Type:      v1alpha1.JobTypeProvision,
				State:     v1alpha1.JobStateSucceeded,
				Timestamp: metav1.Now(),
			}}
			Expect(k8sClient.Status().Update(ctx, tenantJobHistory)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantJobHistory)).To(Succeed())
			drainEvents(fakeRecorder)

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnJobHistory))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(deprovTriggers).To(BeZero())
			Expect(k8sClient.Get(ctx, nnJobHistory, tenantJobHistory)).To(Succeed())
			Expect(tenantJobHistory.Finalizers).To(ContainElement(storageFinalizer))
			Expect(drainEvents(fakeRecorder)).To(ContainElement(And(
				ContainSubstring("StorageTeardownBlocked"),
				ContainSubstring("storage backend job history"),
			)))

			By("removing the finalizer once both deprovision stages already succeeded, even though job history remains")
			Expect(k8sClient.Get(ctx, nnJobHistory, tenantJobHistory)).To(Succeed())
			tenantJobHistory.Status.ClusterStorageJobs = []v1alpha1.JobStatus{{
				JobID:     "cs-deprov-done",
				Type:      v1alpha1.JobTypeDeprovision,
				State:     v1alpha1.JobStateSucceeded,
				Timestamp: metav1.Now(),
			}}
			tenantJobHistory.Status.StorageBackendJobs = append(tenantJobHistory.Status.StorageBackendJobs, v1alpha1.JobStatus{
				JobID:     "be-deprov-done",
				Type:      v1alpha1.JobTypeDeprovision,
				State:     v1alpha1.JobStateSucceeded,
				Timestamp: metav1.NewTime(time.Now().Add(time.Second)),
			})
			Expect(k8sClient.Status().Update(ctx, tenantJobHistory)).To(Succeed())

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnJobHistory))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(deprovTriggers).To(BeZero())
			err = k8sClient.Get(ctx, nnJobHistory, tenantJobHistory)
			if err == nil {
				Expect(tenantJobHistory.Finalizers).NotTo(ContainElement(storageFinalizer))
			} else {
				Expect(client.IgnoreNotFound(err)).To(Succeed())
			}

			By("removing the finalizer when 0 OSAC tiers resolve and only a customer-created tenant StorageClass remains")
			nameCustomerSC := "csp-delete-customer-sc-remains"
			createReadyTenantForStorage(ctx, nameCustomerSC, testNamespace)
			nnCustomerSC := types.NamespacedName{Name: nameCustomerSC, Namespace: testNamespace}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnCustomerSC))
			Expect(err).NotTo(HaveOccurred())
			createLabeledStorageClass(ctx, "customer-sc-"+nameCustomerSC, nameCustomerSC, "osac-gold")
			waitForStorageClassInCache("customer-sc-" + nameCustomerSC)

			tenantCustomerSC := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnCustomerSC, tenantCustomerSC)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantCustomerSC)).To(Succeed())

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnCustomerSC))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(deprovTriggers).To(BeZero())
			err = k8sClient.Get(ctx, nnCustomerSC, tenantCustomerSC)
			if err == nil {
				Expect(tenantCustomerSC.Finalizers).NotTo(ContainElement(storageFinalizer))
			} else {
				Expect(client.IgnoreNotFound(err)).To(Succeed())
			}

			By("retaining storageFinalizer, preserving CaaS ClusterOrder finalizer, emitting TierResolutionFailed, and requeueing without triggering empty-tier deprovisioning when a tier was skipped by resolveTierDefinitions")
			deprovTriggers = 0
			nameSkippedTier := "csp-delete-skipped-tier"
			createReadyTenantForStorage(ctx, nameSkippedTier, testNamespace)
			nnSkipped := types.NamespacedName{Name: nameSkippedTier, Namespace: testNamespace}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnSkipped))
			Expect(err).NotTo(HaveOccurred())
			for len(fakeRecorder.Events) > 0 {
				<-fakeRecorder.Events
			}

			coSkipped := newClusterOrder("co-skipped-"+nameSkippedTier, testNamespace, map[string]string{
				osacTenantKey: nameSkippedTier,
			})
			controllerutil.AddFinalizer(coSkipped, clusterStorageFinalizer)
			Expect(k8sClient.Create(ctx, coSkipped)).To(Succeed())
			DeferCleanup(func() {
				updated := &v1alpha1.ClusterOrder{}
				if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(coSkipped), updated); err == nil {
					if controllerutil.RemoveFinalizer(updated, clusterStorageFinalizer) {
						Expect(k8sClient.Update(ctx, updated)).To(Succeed())
					}
				}
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, coSkipped))).To(Succeed())
			})
			waitForIndexedClientObject(coSkipped)

			// Now return a tier whose backend is NotFound (skipped during resolution -> 0 osacTiers, skippedOSACTiers=true).
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("osac-skipped-tier", "backend-missing"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return nil, status.Error(codes.NotFound, "backend not found")
				},
			}
			tenantSkipped := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnSkipped, tenantSkipped)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantSkipped)).To(Succeed())

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnSkipped))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(deprovTriggers).To(BeZero())
			Expect(k8sClient.Get(ctx, nnSkipped, tenantSkipped)).To(Succeed())
			Expect(tenantSkipped.Finalizers).To(ContainElement(storageFinalizer))

			updatedCOSkipped := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(coSkipped), updatedCOSkipped)).To(Succeed())
			Expect(updatedCOSkipped.Finalizers).To(ContainElement(clusterStorageFinalizer))

			var skippedEvents []string
			for len(fakeRecorder.Events) > 0 {
				skippedEvents = append(skippedEvents, <-fakeRecorder.Events)
			}
			Expect(skippedEvents).To(ContainElement(And(
				ContainSubstring("TierResolutionFailed"),
				ContainSubstring("One or more storage tiers could not be resolved during deletion, deferring deprovisioning"),
			)))

			controllerutil.RemoveFinalizer(tenantSkipped, storageFinalizer)
			Expect(k8sClient.Update(ctx, tenantSkipped)).To(Succeed())

			By("retaining storageFinalizer for a pure-CSP Tenant when an unrelated catalog tier is skipped")
			deprovTriggers = 0
			namePureCSPSkipped := "csp-delete-pure-csp-unrelated-skipped"
			createReadyTenantForStorage(ctx, namePureCSPSkipped, testNamespace)
			nnPureCSPSkipped := types.NamespacedName{Name: namePureCSPSkipped, Namespace: testNamespace}
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-del-gold", "backend-csp"),
							newTestStorageTier("osac-unrelated-skipped", "backend-missing"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, req *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					if req.GetId() == "backend-csp" {
						return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
					}
					return nil, status.Error(codes.NotFound, "backend not found")
				},
			}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnPureCSPSkipped))
			Expect(err).NotTo(HaveOccurred())
			for len(fakeRecorder.Events) > 0 {
				<-fakeRecorder.Events
			}

			tenantPureCSPSkipped := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnPureCSPSkipped, tenantPureCSPSkipped)).To(Succeed())
			Expect(tenantPureCSPSkipped.Finalizers).To(ContainElement(storageFinalizer))
			Expect(k8sClient.Delete(ctx, tenantPureCSPSkipped)).To(Succeed())

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnPureCSPSkipped))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(deprovTriggers).To(BeZero())
			Expect(k8sClient.Get(ctx, nnPureCSPSkipped, tenantPureCSPSkipped)).To(Succeed())
			Expect(tenantPureCSPSkipped.Finalizers).To(ContainElement(storageFinalizer))
			Expect(drainEvents(fakeRecorder)).To(ContainElement(ContainSubstring("TierResolutionFailed")))

			controllerutil.RemoveFinalizer(tenantPureCSPSkipped, storageFinalizer)
			Expect(k8sClient.Update(ctx, tenantPureCSPSkipped)).To(Succeed())
		})

		It("should not skip cluster or backend deprovisioning when 0 OSAC tiers resolve but a deprovision job is active or failed with BlockDeletionOnFailure", func() {
			csPolls := 0
			bePolls := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					bePolls++
					return provisioning.ProvisionStatus{
						JobID:   jobID,
						State:   v1alpha1.JobStateRunning,
						Message: "still running",
					}, nil
				},
			}
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				getDeprovisionStatusFunc: func(_ context.Context, _ client.Object, jobID string) (provisioning.ProvisionStatus, error) {
					csPolls++
					return provisioning.ProvisionStatus{
						JobID:   jobID,
						State:   v1alpha1.JobStateRunning,
						Message: "still running",
					}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return &privatev1.StorageTiersListResponse{}, nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{}

			By("continuing to poll an active ClusterStorageJobs deprovision job when 0 OSAC tiers resolve")
			nameActiveCS := "csp-delete-active-cs-deprov"
			createReadyTenantForStorage(ctx, nameActiveCS, testNamespace)
			nnActiveCS := types.NamespacedName{Name: nameActiveCS, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nnActiveCS))
			Expect(err).NotTo(HaveOccurred())

			tenantActiveCS := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnActiveCS, tenantActiveCS)).To(Succeed())
			tenantActiveCS.Status.ClusterStorageJobs = []v1alpha1.JobStatus{
				{
					JobID:     "cs-deprov-running",
					Type:      v1alpha1.JobTypeDeprovision,
					State:     v1alpha1.JobStateRunning,
					Timestamp: metav1.Now(),
				},
			}
			Expect(k8sClient.Status().Update(ctx, tenantActiveCS)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantActiveCS)).To(Succeed())

			res, err := r.Reconcile(ctx, storageReconcileRequest(nnActiveCS))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(csPolls).To(Equal(1))
			Expect(k8sClient.Get(ctx, nnActiveCS, tenantActiveCS)).To(Succeed())
			Expect(tenantActiveCS.Finalizers).To(ContainElement(storageFinalizer))

			By("blocking deletion on a failed ClusterStorageJobs deprovision job with BlockDeletionOnFailure=true when 0 OSAC tiers resolve")
			Expect(k8sClient.Get(ctx, nnActiveCS, tenantActiveCS)).To(Succeed())
			tenantActiveCS.Status.ClusterStorageJobs = []v1alpha1.JobStatus{
				{
					JobID:                  "cs-deprov-failed",
					Type:                   v1alpha1.JobTypeDeprovision,
					State:                  v1alpha1.JobStateFailed,
					BlockDeletionOnFailure: true,
					Timestamp:              metav1.Now(),
				},
			}
			Expect(k8sClient.Status().Update(ctx, tenantActiveCS)).To(Succeed())

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnActiveCS))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeNumerically(">", 0))
			Expect(k8sClient.Get(ctx, nnActiveCS, tenantActiveCS)).To(Succeed())
			Expect(tenantActiveCS.Finalizers).To(ContainElement(storageFinalizer))

			controllerutil.RemoveFinalizer(tenantActiveCS, storageFinalizer)
			Expect(k8sClient.Update(ctx, tenantActiveCS)).To(Succeed())

			By("continuing to poll an active StorageBackendJobs deprovision job when 0 OSAC tiers resolve")
			nameActiveBE := "csp-delete-active-be-deprov"
			createReadyTenantForStorage(ctx, nameActiveBE, testNamespace)
			nnActiveBE := types.NamespacedName{Name: nameActiveBE, Namespace: testNamespace}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nnActiveBE))
			Expect(err).NotTo(HaveOccurred())

			tenantActiveBE := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nnActiveBE, tenantActiveBE)).To(Succeed())
			tenantActiveBE.Status.StorageBackendJobs = []v1alpha1.JobStatus{
				{
					JobID:     "be-deprov-running",
					Type:      v1alpha1.JobTypeDeprovision,
					State:     v1alpha1.JobStateRunning,
					Timestamp: metav1.Now(),
				},
			}
			Expect(k8sClient.Status().Update(ctx, tenantActiveBE)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenantActiveBE)).To(Succeed())

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnActiveBE))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(bePolls).To(Equal(1))
			Expect(k8sClient.Get(ctx, nnActiveBE, tenantActiveBE)).To(Succeed())
			Expect(tenantActiveBE.Finalizers).To(ContainElement(storageFinalizer))

			By("blocking deletion on a failed StorageBackendJobs deprovision job with BlockDeletionOnFailure=true when 0 OSAC tiers resolve")
			Expect(k8sClient.Get(ctx, nnActiveBE, tenantActiveBE)).To(Succeed())
			tenantActiveBE.Status.StorageBackendJobs = []v1alpha1.JobStatus{
				{
					JobID:                  "be-deprov-failed",
					Type:                   v1alpha1.JobTypeDeprovision,
					State:                  v1alpha1.JobStateFailed,
					BlockDeletionOnFailure: true,
					Timestamp:              metav1.Now(),
				},
			}
			Expect(k8sClient.Status().Update(ctx, tenantActiveBE)).To(Succeed())

			res, err = r.Reconcile(ctx, storageReconcileRequest(nnActiveBE))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeNumerically(">", 0))
			Expect(k8sClient.Get(ctx, nnActiveBE, tenantActiveBE)).To(Succeed())
			Expect(tenantActiveBE.Finalizers).To(ContainElement(storageFinalizer))

			controllerutil.RemoveFinalizer(tenantActiveBE, storageFinalizer)
			Expect(k8sClient.Update(ctx, tenantActiveBE)).To(Succeed())
		})

		It("should retain storageFinalizer and requeue on handleDelete while a tenant ComputeInstance or Volume CR still exists on the hub", func() {
			deprovTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerDeprovisionFunc: func(context.Context, client.Object, []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovTriggers++
					return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "unexpected-be-del"}, nil
				},
			}
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerDeprovisionFunc: func(context.Context, client.Object, []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					deprovTriggers++
					return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "unexpected-cs-del"}, nil
				},
			}

			createLabeledStorageClass(ctx, "csp-workload-wait-sc", cspManagedTenantValue, "csp-del-gold")
			waitForStorageClassInCache("csp-workload-wait-sc")

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-del-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			name := "csp-delete-waits-for-workloads"
			createReadyTenantForStorage(ctx, name, testNamespace)
			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			ci := &v1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-ci-" + name,
					Namespace:   testNamespace,
					Annotations: map[string]string{osacTenantKey: name},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, ci)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, ci))).To(Succeed())
			})
			waitForIndexedClientObject(ci)

			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(deprovTriggers).To(BeZero())
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			vol := &v1alpha1.Volume{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "test-vol-" + name,
					Namespace:   testNamespace,
					Annotations: map[string]string{osacTenantKey: name},
				},
				Spec: v1alpha1.VolumeSpec{
					StorageTier: "csp-del-gold",
					SizeGiB:     10,
					AccessMode:  v1alpha1.VolumeAccessModeReadWriteOnce,
				},
			}
			Expect(k8sClient.Create(ctx, vol)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, vol))).To(Succeed())
			})
			waitForIndexedClientObject(vol)

			Expect(k8sClient.Delete(ctx, ci)).To(Succeed())
			waitForIndexedClientObjectGone(ci)

			res, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))
			Expect(deprovTriggers).To(BeZero())
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Finalizers).To(ContainElement(storageFinalizer))

			otherTenant := "other-tenant-" + name
			otherCI := &v1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "other-ci-" + name,
					Namespace:   testNamespace,
					Annotations: map[string]string{osacTenantKey: otherTenant},
				},
				Spec: newTestComputeInstanceSpec("test_template"),
			}
			Expect(k8sClient.Create(ctx, otherCI)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, otherCI))).To(Succeed())
			})
			waitForIndexedClientObject(otherCI)

			otherVol := &v1alpha1.Volume{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "other-vol-" + name,
					Namespace:   testNamespace,
					Annotations: map[string]string{osacTenantKey: otherTenant},
				},
				Spec: v1alpha1.VolumeSpec{
					StorageTier: "csp-del-gold",
					SizeGiB:     10,
					AccessMode:  v1alpha1.VolumeAccessModeReadWriteOnce,
				},
			}
			Expect(k8sClient.Create(ctx, otherVol)).To(Succeed())
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, otherVol))).To(Succeed())
			})
			waitForIndexedClientObject(otherVol)

			Expect(k8sClient.Delete(ctx, vol)).To(Succeed())
			waitForIndexedClientObjectGone(vol)

			res, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(deprovTriggers).To(BeZero())

			err = k8sClient.Get(ctx, nn, tenant)
			if err == nil {
				Expect(tenant.Finalizers).NotTo(ContainElement(storageFinalizer))
			} else {
				Expect(client.IgnoreNotFound(err)).To(Succeed())
			}
		})

		It("should filter workload watch events to deletions and map them only to deleting Tenants", func() {
			pred := tenantWorkloadDeletePredicate()
			annotatedCI := &v1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "watch-pred-ci",
					Namespace:   testNamespace,
					Annotations: map[string]string{osacTenantKey: "some-tenant"},
				},
			}
			unannotatedCI := &v1alpha1.ComputeInstance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "watch-pred-ci-no-tenant",
					Namespace: testNamespace,
				},
			}
			Expect(pred.Create(event.CreateEvent{Object: annotatedCI})).To(BeFalse())
			Expect(pred.Update(event.UpdateEvent{ObjectNew: annotatedCI})).To(BeFalse())
			Expect(pred.Generic(event.GenericEvent{Object: annotatedCI})).To(BeFalse())
			Expect(pred.Delete(event.DeleteEvent{Object: unannotatedCI})).To(BeFalse())
			Expect(pred.Delete(event.DeleteEvent{Object: annotatedCI})).To(BeTrue())

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient

			name := "watch-map-deleting-tenant"
			createReadyTenantForStorage(ctx, name, testNamespace)
			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			vol := &v1alpha1.Volume{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "watch-map-vol",
					Namespace:   testNamespace,
					Annotations: map[string]string{osacTenantKey: name},
				},
			}
			Expect(r.mapTenantWorkloadToDeletingTenant(ctx, vol)).To(BeEmpty())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())
			Expect(r.mapTenantWorkloadToDeletingTenant(ctx, vol)).To(ConsistOf(
				reconcile.Request{NamespacedName: nn},
			))

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			controllerutil.RemoveFinalizer(tenant, storageFinalizer)
			Expect(k8sClient.Update(ctx, tenant)).To(Succeed())
		})

		It("should fail closed without querying local StorageClasses when r.targetCluster is remote and not registered", func() {
			name := "csp-remote-fail-closed"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-remote-local-sc", cspManagedTenantValue, "csp-remote-gold")
			waitForStorageClassInCache("csp-remote-local-sc")

			r := NewStorageReconciler(
				testMcManager, testNamespace, "remote",
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-remote-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)).To(BeNil())
			Expect(tenant.Status.StorageClasses).To(BeEmpty())
		})

		It("should return false from backendRegistered and not trigger BackendProvider when only cspManaged backends are registered and no tiers exist yet", func() {
			name := "csp-pure-backend-only-no-tiers"
			createReadyTenantForStorage(ctx, name, testNamespace)

			backendTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					backendTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected-be", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return &privatev1.StorageTiersListResponse{}, nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: func(context.Context, *privatev1.StorageBackendsListRequest, ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
					return privatev1.StorageBackendsListResponse_builder{
						Total: 1,
						Items: []*privatev1.StorageBackend{
							privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "aws-ebs",
									CspManaged: true,
								}.Build(),
							}.Build(),
						},
					}.Build(), nil
				},
			}

			registered, err := r.backendRegistered(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(registered).To(BeFalse())

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(backendTriggers).To(BeZero())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNoProvider))
			Expect(backendCond.Message).To(ContainSubstring("no storage backend registered"))
		})

		It("should preserve status.storageClasses and StorageReady=True when tier resolution fails on an already-onboarded pure-CSP tenant", func() {
			name := "csp-pure-tier-err-preserves-status"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-preserve-gold-sc", cspManagedTenantValue, "csp-preserve-gold")
			waitForStorageClassInCache("csp-preserve-gold-sc")

			failTiers := false
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					if failTiers {
						return nil, status.Error(codes.Unavailable, "fulfillment service unreachable")
					}
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-preserve-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)).NotTo(BeNil())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-preserve-gold-sc", Tier: "csp-preserve-gold"},
			}))

			// Simulate transient Tier API outage on subsequent reconcile.
			failTiers = true
			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cspCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil(), "existing StorageReady condition must not be wiped on transient tier error")
			Expect(cspCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-preserve-gold-sc", Tier: "csp-preserve-gold"},
			}), "existing status.storageClasses must not be wiped on transient tier error")
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal("TierResolutionFailed"))
		})

		It("should trigger 0 BackendProvider and 0 ClusterStorageProvider AAP jobs and skip SecretsClient.Get when reconciling a Tenant against a cspManaged=true VAST backend with supplied credentials", func() {
			name := "csp-pure-vast-with-creds"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-vast-gold-sc", cspManagedTenantValue, "csp-vast-gold")
			waitForStorageClassInCache("csp-vast-gold-sc")

			backendTriggers := 0
			clusterTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					backendTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected-be", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					clusterTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected-cs", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}

			secretsClient := &mockSecretsClient{
				getFunc: func(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
					Fail("SecretsClient.Get must not be called for a cspManaged=true VAST backend")
					return nil, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.SecretsClient = secretsClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-vast-gold", "be-csp-vast"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return privatev1.StorageBackendsGetResponse_builder{
						Object: privatev1.StorageBackend_builder{
							Spec: privatev1.StorageBackendSpec_builder{
								Provider:   "vast",
								CspManaged: true,
								Endpoint:   "https://vast-csp.example.com",
								Credentials: privatev1.StorageBackendCredentials_builder{
									Username:       testBackendUsername,
									Password:       testBackendPassword,
									PasswordSecret: privatev1.SecretLocalReference_builder{Id: "vast-csp-secret"}.Build(),
								}.Build(),
							}.Build(),
						}.Build(),
					}.Build(), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(backendTriggers).To(BeZero())
			Expect(clusterTriggers).To(BeZero())
			Expect(secretsClient.getCallCount).To(BeZero())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			srCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(srCond).NotTo(BeNil())
			Expect(srCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(srCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)).To(BeNil())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)).To(BeNil())
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-vast-gold-sc", Tier: "csp-vast-gold"},
			}))
		})
	})

	Context("Comingled storage (cspManaged + OSAC-managed tiers)", func() {
		configureComingledClients := func(r *StorageReconciler, cspTierName, osacTierName string) {
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier(cspTierName, "backend-csp"),
							newTestStorageTier(osacTierName, "backend-vast"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				listFunc: func(context.Context, *privatev1.StorageBackendsListRequest, ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
					return privatev1.StorageBackendsListResponse_builder{
						Total: 2,
						Items: []*privatev1.StorageBackend{
							privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "aws-ebs",
									CspManaged: true,
								}.Build(),
							}.Build(),
							privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "vast",
									CspManaged: false,
								}.Build(),
							}.Build(),
						},
					}.Build(), nil
				},
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-csp":
						return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					default:
						return nil, status.Error(codes.NotFound, "not found")
					}
				},
			}
		}

		It("should complete cspManaged onboarding even when Stage 1 stops early to provision OSAC hub Secret", func() {
			name := "comingled-s1-early-stop"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-gold-s1-sc", cspManagedTenantValue, "csp-gold-s1")
			waitForStorageClassInCache("csp-gold-s1-sc")

			var capturedTiers []provisioning.TierDefinition
			var capturedConns map[string]provisioning.BackendConnection
			backendTriggers := 0
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(pCtx context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					backendTriggers++
					capturedTiers = provisioning.StorageTierDefinitionsFromContext(pCtx)
					capturedConns = provisioning.StorageBackendConnectionsFromContext(pCtx)
					return &provisioning.ProvisionResult{
						JobID:        "be-job-s1",
						InitialState: v1alpha1.JobStateRunning,
					}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			configureComingledClients(r, "csp-gold-s1", "osac-fast")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cspCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonFound))

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))

			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-s1-sc", Tier: "csp-gold-s1"},
			}))

			Expect(backendTriggers).To(Equal(1))
			Expect(capturedTiers).To(HaveLen(1))
			Expect(capturedTiers[0].Name).To(Equal("osac-fast"))
			Expect(capturedConns).To(HaveKey("backend-vast"))
			Expect(capturedConns).NotTo(HaveKey("backend-csp"))
		})

		It("should preserve previously resolved OSAC StorageClasses when Stage 1 stops early on an already-onboarded comingled Tenant", func() {
			name := "comingled-s1-preserve-osac"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-gold-pres-sc", cspManagedTenantValue, "csp-gold-pres")
			waitForStorageClassInCache("csp-gold-pres-sc")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			tenant.Status.StorageClasses = []v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-pres-sc", Tier: "csp-gold-pres"},
				{Name: name + "-osac-fast-sc", Tier: "osac-fast"},
			}
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					return &provisioning.ProvisionResult{
						JobID:        "be-job-preserve",
						InitialState: v1alpha1.JobStateRunning,
					}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			configureComingledClients(r, "csp-gold-pres", "osac-fast")

			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-pres-sc", Tier: "csp-gold-pres"},
				{Name: name + "-osac-fast-sc", Tier: "osac-fast"},
			}), "Stage 1 early stop must not clobber existing OSAC-managed StorageClasses on a comingled Tenant")
		})

		It("should preserve cspResolved in status.storageClasses and isolate ClusterStorageProvider ctx when OSAC StorageClass is missing in Stage 2", func() {
			name := "comingled-s2-missing-osac"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-gold-s2-sc", cspManagedTenantValue, "csp-gold-s2")
			waitForStorageClassInCache("csp-gold-s2-sc")

			createHubSecretForBackend(ctx, name, "backend-vast", "vast", secretsNamespace)

			var capturedTiers []provisioning.TierDefinition
			var capturedConns map[string]provisioning.BackendConnection
			clusterTriggers := 0
			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerProvisionFunc: func(pCtx context.Context, _ client.Object) (*provisioning.ProvisionResult, error) {
					clusterTriggers++
					capturedTiers = provisioning.StorageTierDefinitionsFromContext(pCtx)
					capturedConns = provisioning.StorageBackendConnectionsFromContext(pCtx)
					return &provisioning.ProvisionResult{
						JobID:        "cs-job-s2",
						InitialState: v1alpha1.JobStateRunning,
					}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			configureComingledClients(r, "csp-gold-s2", "osac-fast")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(pollInterval))

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			cspCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionTrue))

			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.Status.StorageBackends).To(Equal([]v1alpha1.StorageBackendStatus{{
				Name:     "backend-vast",
				Provider: "vast",
				Ready:    true,
				Message:  fmt.Sprintf("Hub Secret for backend %q (provider %q, tenant %q) exists", "backend-vast", "vast", name),
			}}))

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(clusterCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))
			Expect(clusterCond.Message).To(ContainSubstring(`tier "osac-fast" has no StorageClass`))
			Expect(clusterCond.Message).NotTo(ContainSubstring("csp-gold-s2"))

			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-s2-sc", Tier: "csp-gold-s2"},
			}))

			Expect(clusterTriggers).To(Equal(1))
			Expect(capturedTiers).To(HaveLen(1))
			Expect(capturedTiers[0].Name).To(Equal("osac-fast"))
			Expect(capturedConns).To(HaveKey("backend-vast"))
			Expect(capturedConns).NotTo(HaveKey("backend-csp"))
		})

		It("should set all three conditions True and merge StorageClasses sorted by Tier when both cspManaged and OSAC StorageClasses exist", func() {
			name := "comingled-both-exist"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-gold-s3-sc", cspManagedTenantValue, "csp-gold-s3")
			createLabeledStorageClass(ctx, name+"-osac-fast-sc", name, "osac-fast")
			waitForStorageClassInCache("csp-gold-s3-sc")
			waitForStorageClassInCache(name + "-osac-fast-sc")

			createHubSecretForBackend(ctx, name, "backend-vast", "vast", secretsNamespace)

			clusterProvider := &mockProvisioningProvider{name: "cluster-mock"}
			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			configureComingledClients(r, "csp-gold-s3", "osac-fast")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady).Status).To(Equal(metav1.ConditionTrue))

			Expect(tenant.Status.StorageBackends).To(HaveLen(1))
			Expect(tenant.Status.StorageBackends[0].Name).To(Equal("backend-vast"))

			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-s3-sc", Tier: "csp-gold-s3"},
				{Name: name + "-osac-fast-sc", Tier: "osac-fast"},
			}))
		})

		It("should preserve cspResolved when pre-provisioned OSAC StorageClass is missing and merge both when present (ClusterStorageProvider == nil)", func() {
			name := "comingled-preprovisioned"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-gold-preprov-sc", cspManagedTenantValue, "csp-gold-preprov")
			waitForStorageClassInCache("csp-gold-preprov-sc")

			createHubSecretForBackend(ctx, name, "backend-vast", "vast", secretsNamespace)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.Recorder = events.NewFakeRecorder(100)
			configureComingledClients(r, "csp-gold-preprov", "osac-fast")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}

			By("reconciling when pre-provisioned OSAC StorageClass is missing (len(result.resolved) == 0)")
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady).Status).To(Equal(metav1.ConditionTrue))

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))
			Expect(clusterCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))
			Expect(clusterCond.Message).To(ContainSubstring(`tier "osac-fast" has no StorageClass`))
			Expect(clusterCond.Message).NotTo(ContainSubstring("csp-gold-preprov"))
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-preprov-sc", Tier: "csp-gold-preprov"},
			}))

			By("reconciling after pre-provisioned OSAC StorageClass is created (len(result.resolved) > 0)")
			createLabeledStorageClass(ctx, name+"-osac-fast-sc", name, "osac-fast")
			waitForStorageClassInCache(name + "-osac-fast-sc")

			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			clusterCond = tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(clusterCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-preprov-sc", Tier: "csp-gold-preprov"},
				{Name: name + "-osac-fast-sc", Tier: "osac-fast"},
			}))
		})

		It("should deprovision only OSAC tiers and backends on handleDelete for a comingled Tenant", func() {
			name := "comingled-delete"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-gold-del-sc", cspManagedTenantValue, "csp-gold-del")
			createLabeledStorageClass(ctx, name+"-osac-fast-sc", name, "osac-fast")
			waitForStorageClassInCache("csp-gold-del-sc")
			waitForStorageClassInCache(name + "-osac-fast-sc")

			vastSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("vast-tenant-config-%s", name),
					Namespace: secretsNamespace,
					Labels: map[string]string{
						osacTenantKey:            name,
						osacStorageProviderLabel: "vast",
					},
				},
				StringData: map[string]string{"provider": "vast"},
			}
			Expect(k8sClient.Create(ctx, vastSecret)).To(Succeed())
			waitForIndexedClientObject(vastSecret)
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, vastSecret))).To(Succeed())
			})

			var clusterDeprovTiers, backendDeprovTiers []provisioning.TierDefinition
			var clusterDeprovConns, backendDeprovConns map[string]provisioning.BackendConnection

			clusterProvider := &mockProvisioningProvider{
				name: "cluster-mock",
				triggerDeprovisionFunc: func(dCtx context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					clusterDeprovTiers = provisioning.StorageTierDefinitionsFromContext(dCtx)
					clusterDeprovConns = provisioning.StorageBackendConnectionsFromContext(dCtx)
					return &provisioning.DeprovisionResult{
						Action: provisioning.DeprovisionTriggered,
						JobID:  "deprov-cs-comingled",
					}, nil
				},
				getDeprovisionStatusFunc: func(context.Context, client.Object, string) (provisioning.ProvisionStatus, error) {
					return provisioning.ProvisionStatus{State: v1alpha1.JobStateSucceeded, Message: "done"}, nil
				},
			}
			backendProvider := &mockProvisioningProvider{
				name: "backend-mock",
				triggerDeprovisionFunc: func(dCtx context.Context, _ client.Object, _ []v1alpha1.JobStatus) (*provisioning.DeprovisionResult, error) {
					backendDeprovTiers = provisioning.StorageTierDefinitionsFromContext(dCtx)
					backendDeprovConns = provisioning.StorageBackendConnectionsFromContext(dCtx)
					return &provisioning.DeprovisionResult{
						Action: provisioning.DeprovisionTriggered,
						JobID:  "deprov-be-comingled",
					}, nil
				},
				getDeprovisionStatusFunc: func(context.Context, client.Object, string) (provisioning.ProvisionStatus, error) {
					return provisioning.ProvisionStatus{State: v1alpha1.JobStateSucceeded, Message: "done"}, nil
				},
			}

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				backendProvider, clusterProvider, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			configureComingledClients(r, "csp-gold-del", "osac-fast")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tenant)).To(Succeed())

			Eventually(func(g Gomega) {
				_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(clusterDeprovTiers).To(HaveLen(1))
				g.Expect(backendDeprovTiers).To(HaveLen(1))
				err = k8sClient.Get(ctx, nn, tenant)
				if err == nil {
					g.Expect(tenant.Finalizers).NotTo(ContainElement(storageFinalizer))
				} else {
					g.Expect(client.IgnoreNotFound(err)).To(Succeed())
				}
			}, 5*time.Second, 100*time.Millisecond).Should(Succeed())

			Expect(clusterDeprovTiers[0].Name).To(Equal("osac-fast"))
			Expect(clusterDeprovConns).To(HaveKey("backend-vast"))
			Expect(clusterDeprovConns).NotTo(HaveKey("backend-csp"))
			Expect(backendDeprovTiers[0].Name).To(Equal("osac-fast"))
			Expect(backendDeprovConns).To(HaveKey("backend-vast"))
			Expect(backendDeprovConns).NotTo(HaveKey("backend-csp"))
		})

		It("should leave StorageReady nil (and remove stale condition) in pure OSAC-managed mode", func() {
			name := "pure-osac-removes-stale-csp-cond"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createHubSecretForBackend(ctx, name, "backend-lvms", "lvms", secretsNamespace)
			createLabeledStorageClass(ctx, name+"-lvms-sc", name, "local")
			waitForStorageClassInCache(name + "-lvms-sc")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			tenant.SetStatusCondition(v1alpha1.TenantConditionStorageReady,
				metav1.ConditionTrue, v1alpha1.TenantReasonFound, "stale csp onboarding condition")
			Expect(k8sClient.Status().Update(ctx, tenant)).To(Succeed())

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("local", "backend-lvms"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestStorageBackendGetResponse("lvms"), nil
				},
			}

			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)).To(BeNil(),
				"pure OSAC-managed mode must not set StorageReady and must remove stale condition")
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady).Status).To(Equal(metav1.ConditionTrue))
		})

		It("should not take the pure-CSP branch when an OSAC tier is skipped during resolution and should keep periodic CSP requeue on Stage 1 stop", func() {
			name := "comingled-skipped-osac-tier"
			createReadyTenantForStorage(ctx, name, testNamespace)
			createLabeledStorageClass(ctx, "csp-gold-skip-sc", cspManagedTenantValue, "csp-gold-skip")
			createLabeledStorageClass(ctx, name+"-osac-fast-sc", name, "osac-fast")
			waitForStorageClassInCache("csp-gold-skip-sc")
			waitForStorageClassInCache(name + "-osac-fast-sc")

			vastSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("vast-tenant-config-%s-backend-vast", name),
					Namespace: secretsNamespace,
					Labels: map[string]string{
						osacTenantKey:             name,
						osacStorageProviderLabel:  "vast",
						osacStorageBackendIDLabel: "backend-vast",
					},
				},
				StringData: map[string]string{"provider": "vast"},
			}
			Expect(k8sClient.Create(ctx, vastSecret)).To(Succeed())
			waitForIndexedClientObject(vastSecret)

			r := NewStorageReconciler(
				testMcManager, testNamespace, mcmanager.LocalCluster,
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.Recorder = events.NewFakeRecorder(100)
			configureComingledClients(r, "csp-gold-skip", "osac-fast")

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			res, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())

			By("simulating a skipped OSAC tier (backend NotFound) while Stage 1 stops early (hub secret removed and BackendProvider == nil)")
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-gold-skip", "backend-csp"),
							newTestStorageTier("osac-fast", "backend-missing"),
						},
					}.Build(), nil
				},
			}
			Expect(k8sClient.Delete(ctx, vastSecret)).To(Succeed())
			waitForIndexedClientObjectGone(vastSecret)

			res, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "csp-gold-skip-sc", Tier: "csp-gold-skip"},
				{Name: name + "-osac-fast-sc", Tier: "osac-fast"},
			}), "skipped OSAC tier must not trigger pure-CSP branch or drop existing OSAC StorageClasses")
			backendCond := tenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)
			Expect(backendCond).NotTo(BeNil())
			Expect(backendCond.Reason).To(Equal(v1alpha1.TenantReasonBackendConfiguredNoProvider))

			By("preventing BackendProvider and ClusterStorageProvider from launching with empty OSAC tier definitions when all OSAC tiers are skipped")
			provTriggers := 0
			noopProv := &mockProvisioningProvider{
				name: "noop-prov",
				triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
					provTriggers++
					return &provisioning.ProvisionResult{JobID: "unexpected-empty-osac-job", InitialState: v1alpha1.JobStateRunning}, nil
				},
			}
			r.BackendProvider = noopProv
			r.ClusterStorageProvider = noopProv
			res, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(provTriggers).To(BeZero(),
				"AAP provisioning must not run when all OSAC tiers were skipped during resolution")

			By("staying on the pure-CSP path when a global tier is skipped on a pure-CSP Tenant with no OSAC backend or state")
			pureCSPName := "pure-csp-with-global-skipped-tier"
			createReadyTenantForStorage(ctx, pureCSPName, testNamespace)
			tiersClient := &mockStorageTiersLister{
				listFunc: r.TiersClient.List,
			}
			backendsClient := &mockStorageBackendsClient{
				listFunc: func(context.Context, *privatev1.StorageBackendsListRequest, ...grpc.CallOption) (*privatev1.StorageBackendsListResponse, error) {
					return privatev1.StorageBackendsListResponse_builder{
						Total: 1,
						Items: []*privatev1.StorageBackend{
							privatev1.StorageBackend_builder{
								Spec: privatev1.StorageBackendSpec_builder{
									Provider:   "aws-ebs",
									CspManaged: true,
								}.Build(),
							}.Build(),
						},
					}.Build(), nil
				},
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					if in.GetId() == "backend-csp" {
						return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
					}
					return nil, status.Error(codes.NotFound, "not found")
				},
			}
			r.TiersClient = tiersClient
			r.BackendsClient = backendsClient
			pureNN := types.NamespacedName{Name: pureCSPName, Namespace: testNamespace}
			res, err = r.Reconcile(ctx, storageReconcileRequest(pureNN))
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(BeZero())
			Expect(provTriggers).To(BeZero(), "pure-CSP Tenant must not trigger AAP provisioning when an unrelated tier is skipped")

			pureTenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, pureNN, pureTenant)).To(Succeed())
			Expect(pureTenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady)).NotTo(BeNil())
			Expect(pureTenant.GetStatusCondition(v1alpha1.TenantConditionStorageReady).Status).To(Equal(metav1.ConditionTrue))
			Expect(pureTenant.GetStatusCondition(v1alpha1.TenantConditionStorageBackendReady)).To(BeNil())
			Expect(pureTenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)).To(BeNil())

			By("batching catalog lookups across multiple Tenants via syncCatalog and emitting a catalogEvents notification only when the catalog changes")
			tiersClient.listCallCount = 0
			backendsClient.getCallCount = 0
			changed, err := r.syncCatalog(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).To(BeTrue(), "initial syncCatalog call must report catalog changed")
			Expect(tiersClient.listCallCount).To(Equal(1))
			Expect(backendsClient.getCallCount).To(Equal(2))
			Eventually(r.catalogEvents).Should(Receive())

			// Subsequent syncCatalog with identical catalog state reports changed=false and emits no event.
			changed, err = r.syncCatalog(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(changed).To(BeFalse(), "unchanged catalog must not re-enqueue Tenants")
			Consistently(r.catalogEvents, 50*time.Millisecond).ShouldNot(Receive())

			// Reconciling Tenants while cachedCatalog is populated makes 0 additional gRPC calls.
			tiersBefore := tiersClient.listCallCount
			backendsBefore := backendsClient.getCallCount
			_, err = r.Reconcile(ctx, storageReconcileRequest(pureNN))
			Expect(err).NotTo(HaveOccurred())
			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())
			Expect(tiersClient.listCallCount).To(Equal(tiersBefore),
				"Tenant reconciles must read from the shared catalog snapshot without per-Tenant TiersClient.List calls")
			Expect(backendsClient.getCallCount).To(Equal(backendsBefore),
				"Tenant reconciles must read from the shared catalog snapshot without per-Tenant BackendsClient.Get calls")

			reqs := r.mapCatalogEventToTenants(ctx, nil)
			Expect(reqs).NotTo(BeEmpty())
		})
	})

	Context("Remote cluster StorageClass target selection", func() {
		It("should resolve csp-managed and tenant-specific StorageClasses from the registered remote cluster while ignoring local StorageClasses", func() {
			name := "csp-remote-registered"
			createReadyTenantForStorage(ctx, name, testNamespace)
			cspCondType := storageOwnedConditionTypes[0]

			// Create local-only CSP and tenant StorageClasses on the management cluster that must be ignored in remote mode.
			createLabeledStorageClass(ctx, "local-only-csp-gold-sc", cspManagedTenantValue, "csp-remote-reg-gold")
			createLabeledStorageClass(ctx, "local-only-csp-extra-sc", cspManagedTenantValue, "csp-remote-reg-local-only")
			createLabeledStorageClass(ctx, "local-only-tenant-vast-sc", name, "osac-remote-fast")
			waitForStorageClassInCache("local-only-csp-gold-sc")
			waitForStorageClassInCache("local-only-csp-extra-sc")
			waitForStorageClassInCache("local-only-tenant-vast-sc")

			vastSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("vast-tenant-config-%s", name),
					Namespace: secretsNamespace,
					Labels: map[string]string{
						osacTenantKey:            name,
						osacStorageProviderLabel: "vast",
					},
				},
				StringData: map[string]string{"provider": "vast"},
			}
			Expect(k8sClient.Create(ctx, vastSecret)).To(Succeed())
			waitForIndexedClientObject(vastSecret)
			DeferCleanup(func() {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, vastSecret))).To(Succeed())
			})

			remoteScheme := runtime.NewScheme()
			Expect(clientgoscheme.AddToScheme(remoteScheme)).To(Succeed())
			remoteCSPStorageClass := &storagev1.StorageClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: "remote-csp-gold-sc",
					Labels: map[string]string{
						osacTenantKey:        cspManagedTenantValue,
						osacStorageTierLabel: "csp-remote-reg-gold",
					},
				},
				Provisioner: "ebs.csi.aws.com",
			}
			remoteTenantStorageClass := &storagev1.StorageClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: name + "-remote-vast-sc",
					Labels: map[string]string{
						osacTenantKey:        name,
						osacStorageTierLabel: "osac-remote-fast",
					},
				},
				Provisioner: "csi.vastdata.com",
			}
			remoteClient := fake.NewClientBuilder().
				WithScheme(remoteScheme).
				WithObjects(remoteCSPStorageClass, remoteTenantStorageClass).
				Build()

			remoteMgr := newRemoteTestMcManager(remoteClient)
			r := NewStorageReconciler(
				remoteMgr, testNamespace, "remote",
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-remote-reg-gold", "backend-csp"),
							newTestStorageTier("osac-remote-fast", "backend-vast"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-csp":
						return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					default:
						return nil, status.Error(codes.NotFound, "not found")
					}
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			cspCond := tenant.GetStatusCondition(cspCondType)
			Expect(cspCond).NotTo(BeNil())
			Expect(cspCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
			Expect(cspCond.Message).To(ContainSubstring(`tier "csp-remote-reg-gold": StorageClass "remote-csp-gold-sc" (csp-managed)`))
			Expect(cspCond.Message).NotTo(ContainSubstring("local-only-csp-gold-sc"))

			clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
			Expect(clusterCond).NotTo(BeNil())
			Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.Status.ClusterStorage).To(ContainElement(v1alpha1.ClusterStorageStatus{
				ClusterName: "remote",
				Ready:       true,
				Reason:      v1alpha1.TenantReasonFound,
			}))

			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "remote-csp-gold-sc", Tier: "csp-remote-reg-gold"},
				{Name: name + "-remote-vast-sc", Tier: "osac-remote-fast"},
			}))
		})

		It("should fail closed without falling back to local StorageClasses when remote StorageClass List returns Forbidden, and preserve latched readiness on later Forbidden errors", func() {
			name := "csp-remote-forbidden"
			createReadyTenantForStorage(ctx, name, testNamespace)
			cspCondType := storageOwnedConditionTypes[0]

			// Local management cluster has a matching StorageClass that must never be used when remote target is configured.
			createLabeledStorageClass(ctx, "local-forbidden-fallback-sc", cspManagedTenantValue, "csp-remote-forbid-gold")
			waitForStorageClassInCache("local-forbidden-fallback-sc")

			remoteScheme := runtime.NewScheme()
			Expect(clientgoscheme.AddToScheme(remoteScheme)).To(Succeed())
			remoteSC := &storagev1.StorageClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: "remote-forbid-gold-sc",
					Labels: map[string]string{
						osacTenantKey:        cspManagedTenantValue,
						osacStorageTierLabel: "csp-remote-forbid-gold",
					},
				},
				Provisioner: "ebs.csi.aws.com",
			}
			forbidRemoteList := true
			remoteClient := fake.NewClientBuilder().
				WithScheme(remoteScheme).
				WithObjects(remoteSC).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if forbidRemoteList {
							return apierrors.NewForbidden(storagev1.Resource("storageclasses"), "", errors.New("forbidden"))
						}
						return c.List(ctx, list, opts...)
					},
				}).
				Build()

			remoteMgr := newRemoteTestMcManager(remoteClient)
			r := NewStorageReconciler(
				remoteMgr, testNamespace, "remote",
				nil, nil, pollInterval,
				provisioning.DefaultMaxJobHistory,
			)
			r.Client = k8sClient
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-remote-forbid-gold", "backend-csp"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, _ *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
				},
			}

			nn := types.NamespacedName{Name: name, Namespace: testNamespace}

			By("returning Forbidden on initial onboarding and leaving CSP storage readiness condition unset without using local StorageClasses")
			_, err := r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsForbidden(err)).To(BeTrue())

			tenant := &v1alpha1.Tenant{}
			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(cspCondType)).To(BeNil())
			Expect(tenant.Status.StorageClasses).To(BeEmpty())

			By("completing onboarding once remote RBAC allows StorageClass List")
			forbidRemoteList = false
			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(cspCondType)).NotTo(BeNil())
			Expect(tenant.GetStatusCondition(cspCondType).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "remote-forbid-gold-sc", Tier: "csp-remote-forbid-gold"},
			}))

			By("preserving latched CSP storage readiness ConditionTrue and existing status.storageClasses if a later reconcile encounters Forbidden")
			forbidRemoteList = true
			_, err = r.Reconcile(ctx, storageReconcileRequest(nn))
			Expect(err).To(HaveOccurred())
			Expect(apierrors.IsForbidden(err)).To(BeTrue())

			Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())
			Expect(tenant.GetStatusCondition(cspCondType)).NotTo(BeNil())
			Expect(tenant.GetStatusCondition(cspCondType).Status).To(Equal(metav1.ConditionTrue))
			Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
				{Name: "remote-forbid-gold-sc", Tier: "csp-remote-forbid-gold"},
			}))
		})

		It("should automatically reconcile CSP and tenant StorageClasses via live MultiClusterWatch across two separate envtest API servers", func() {
			name := "csp-remote-live-watch"
			secondTenantName := "csp-remote-live-watch-second"
			watchNamespace := "test-remote-watch-ns"
			cspCondType := storageOwnedConditionTypes[0]

			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: watchNamespace}}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, ns))).To(Succeed())

			By("starting a second independent envtest API server for the remote workload cluster")
			remoteTestEnv := &envtest.Environment{
				BinaryAssetsDirectory: testEnv.BinaryAssetsDirectory,
			}
			remoteCfg, err := remoteTestEnv.Start()
			Expect(err).NotTo(HaveOccurred())
			Expect(remoteCfg).NotTo(BeNil())
			DeferCleanup(func() {
				Expect(remoteTestEnv.Stop()).To(Succeed())
			})

			By("writing the remote API server rest.Config to a kubeconfig file and loading it via clientcmd")
			remoteKubeconfigPath := filepath.Join(GinkgoT().TempDir(), "remote-envtest.kubeconfig")
			remoteAPIConfig := clientcmdapi.Config{
				Clusters: map[string]*clientcmdapi.Cluster{
					"remote": {
						Server:                   remoteCfg.Host,
						CertificateAuthorityData: remoteCfg.CAData,
						CertificateAuthority:     remoteCfg.CAFile,
						InsecureSkipTLSVerify:    remoteCfg.Insecure,
					},
				},
				AuthInfos: map[string]*clientcmdapi.AuthInfo{
					"remote-user": {
						ClientCertificateData: remoteCfg.CertData,
						ClientCertificate:     remoteCfg.CertFile,
						ClientKeyData:         remoteCfg.KeyData,
						ClientKey:             remoteCfg.KeyFile,
						Token:                 remoteCfg.BearerToken,
					},
				},
				Contexts: map[string]*clientcmdapi.Context{
					"remote": {
						Cluster:  "remote",
						AuthInfo: "remote-user",
					},
				},
				CurrentContext: "remote",
			}
			Expect(clientcmd.WriteToFile(remoteAPIConfig, remoteKubeconfigPath)).To(Succeed())
			loadedRemoteCfg, err := clientcmd.BuildConfigFromFlags("", remoteKubeconfigPath)
			Expect(err).NotTo(HaveOccurred())

			remoteScheme := runtime.NewScheme()
			Expect(clientgoscheme.AddToScheme(remoteScheme)).To(Succeed())
			remoteK8sClient, err := client.New(loadedRemoteCfg, client.Options{Scheme: remoteScheme})
			Expect(err).NotTo(HaveOccurred())

			remoteCluster, err := cluster.New(loadedRemoteCfg, func(o *cluster.Options) {
				o.Scheme = remoteScheme
			})
			Expect(err).NotTo(HaveOccurred())

			localMgr, err := ctrl.NewManager(cfg, ctrl.Options{
				Scheme:     k8sClient.Scheme(),
				Metrics:    metricsserver.Options{BindAddress: "0"},
				Controller: ctrlconfig.Controller{SkipNameValidation: ptr.To(true)},
			})
			Expect(err).NotTo(HaveOccurred())

			remoteProvider := single.New("remote", remoteCluster)
			mcMgr, err := mcmanager.WithMultiCluster(localMgr, remoteProvider)
			Expect(err).NotTo(HaveOccurred())

			r := NewStorageReconciler(
				mcMgr, watchNamespace, "remote",
				nil, nil, 10*time.Minute,
				provisioning.DefaultMaxJobHistory,
			)
			r.TiersClient = &mockStorageTiersLister{
				listFunc: func(context.Context, *privatev1.StorageTiersListRequest, ...grpc.CallOption) (*privatev1.StorageTiersListResponse, error) {
					return privatev1.StorageTiersListResponse_builder{
						Items: []*privatev1.StorageTier{
							newTestStorageTier("csp-live-watch-gold", "backend-csp"),
							newTestStorageTier("osac-live-watch-fast", "backend-vast"),
						},
					}.Build(), nil
				},
			}
			r.BackendsClient = &mockStorageBackendsClient{
				getFunc: func(_ context.Context, in *privatev1.StorageBackendsGetRequest, _ ...grpc.CallOption) (*privatev1.StorageBackendsGetResponse, error) {
					switch in.GetId() {
					case "backend-csp":
						return newTestCSPManagedBackendGetResponse("aws-ebs"), nil
					case "backend-vast":
						return newTestStorageBackendGetResponse("vast"), nil
					default:
						return nil, status.Error(codes.NotFound, "not found")
					}
				},
			}
			Expect(r.SetupWithManager(mcMgr)).To(Succeed())

			watchCtx, watchCancel := context.WithCancel(ctx)
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				Expect(remoteCluster.Start(watchCtx)).To(Or(BeNil(), MatchError(context.Canceled)))
			}()
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				Expect(remoteProvider.Start(watchCtx, mcMgr)).To(Or(BeNil(), MatchError(context.Canceled)))
			}()
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				Expect(mcMgr.Start(watchCtx)).To(Or(BeNil(), MatchError(context.Canceled)))
			}()
			DeferCleanup(func() {
				watchCancel()
				wg.Wait()
			})

			// Create decoy StorageClasses on the local management cluster that must be ignored.
			createLabeledStorageClass(ctx, "local-live-watch-csp-sc", cspManagedTenantValue, "csp-live-watch-gold")
			createLabeledStorageClass(ctx, "local-live-watch-vast-sc", name, "osac-live-watch-fast")

			for _, tName := range []string{name, secondTenantName} {
				vastSecret := &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name:      fmt.Sprintf("vast-tenant-config-%s", tName),
						Namespace: secretsNamespace,
						Labels: map[string]string{
							osacTenantKey:            tName,
							osacStorageProviderLabel: "vast",
						},
					},
					StringData: map[string]string{"provider": "vast"},
				}
				Expect(k8sClient.Create(ctx, vastSecret)).To(Succeed())
				secretCopy := vastSecret
				DeferCleanup(func() {
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, secretCopy))).To(Succeed())
				})
			}

			createReadyTenantForStorage(ctx, name, watchNamespace)
			createReadyTenantForStorage(ctx, secondTenantName, watchNamespace)
			nn := types.NamespacedName{Name: name, Namespace: watchNamespace}
			secondNN := types.NamespacedName{Name: secondTenantName, Namespace: watchNamespace}
			for _, tenantKey := range []types.NamespacedName{nn, secondNN} {
				keyCopy := tenantKey
				DeferCleanup(func() {
					t := &v1alpha1.Tenant{}
					if err := k8sClient.Get(ctx, keyCopy, t); err == nil {
						t.Finalizers = nil
						Expect(k8sClient.Update(ctx, t)).To(Succeed())
						Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, t))).To(Succeed())
					}
				})
			}

			By("observing initial automatic Tenant reconciliation on local cluster with remote StorageClasses still absent")
			for _, tenantKey := range []types.NamespacedName{nn, secondNN} {
				Eventually(func(g Gomega) {
					tenant := &v1alpha1.Tenant{}
					g.Expect(k8sClient.Get(ctx, tenantKey, tenant)).To(Succeed())
					cspCond := tenant.GetStatusCondition(cspCondType)
					g.Expect(cspCond).NotTo(BeNil())
					g.Expect(cspCond.Status).To(Equal(metav1.ConditionFalse))
					g.Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))
					g.Expect(tenant.Status.StorageClasses).To(BeEmpty())
				}, 10*time.Second, 100*time.Millisecond).Should(Succeed())
			}

			By("creating CSP and tenant StorageClasses on the second envtest API server and verifying MultiClusterWatch fan-out")
			remoteCSPSC := &storagev1.StorageClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: "remote-live-watch-csp-sc",
					Labels: map[string]string{
						osacTenantKey:        cspManagedTenantValue,
						osacStorageTierLabel: "csp-live-watch-gold",
					},
				},
				Provisioner: "ebs.csi.aws.com",
			}
			Expect(remoteK8sClient.Create(ctx, remoteCSPSC)).To(Succeed())

			remoteTenantSC := &storagev1.StorageClass{
				ObjectMeta: metav1.ObjectMeta{
					Name: name + "-remote-live-vast-sc",
					Labels: map[string]string{
						osacTenantKey:        name,
						osacStorageTierLabel: "osac-live-watch-fast",
					},
				},
				Provisioner: "csi.vastdata.com",
			}
			Expect(remoteK8sClient.Create(ctx, remoteTenantSC)).To(Succeed())

			Eventually(func(g Gomega) {
				tenant := &v1alpha1.Tenant{}
				g.Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

				cspCond := tenant.GetStatusCondition(cspCondType)
				g.Expect(cspCond).NotTo(BeNil())
				g.Expect(cspCond.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(cspCond.Reason).To(Equal(v1alpha1.TenantReasonFound))
				g.Expect(cspCond.Message).To(ContainSubstring(`tier "csp-live-watch-gold": StorageClass "remote-live-watch-csp-sc" (csp-managed)`))

				clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
				g.Expect(clusterCond).NotTo(BeNil())
				g.Expect(clusterCond.Status).To(Equal(metav1.ConditionTrue))

				g.Expect(tenant.Status.ClusterStorage).To(ContainElement(v1alpha1.ClusterStorageStatus{
					ClusterName: "remote",
					Ready:       true,
					Reason:      v1alpha1.TenantReasonFound,
				}))
				g.Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
					{Name: "remote-live-watch-csp-sc", Tier: "csp-live-watch-gold"},
					{Name: name + "-remote-live-vast-sc", Tier: "osac-live-watch-fast"},
				}))

				secondTenant := &v1alpha1.Tenant{}
				g.Expect(k8sClient.Get(ctx, secondNN, secondTenant)).To(Succeed())
				secondCSPCond := secondTenant.GetStatusCondition(cspCondType)
				g.Expect(secondCSPCond).NotTo(BeNil())
				g.Expect(secondCSPCond.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(secondTenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
					{Name: "remote-live-watch-csp-sc", Tier: "csp-live-watch-gold"},
				}))
			}, 10*time.Second, 100*time.Millisecond).Should(Succeed())

			By("deleting the tenant StorageClass on the remote API server and verifying MultiClusterWatch updates Tenant.status.storageClasses")
			Expect(remoteK8sClient.Delete(ctx, remoteTenantSC)).To(Succeed())

			Eventually(func(g Gomega) {
				tenant := &v1alpha1.Tenant{}
				g.Expect(k8sClient.Get(ctx, nn, tenant)).To(Succeed())

				clusterCond := tenant.GetStatusCondition(v1alpha1.TenantConditionClusterStorageReady)
				g.Expect(clusterCond).NotTo(BeNil())
				g.Expect(clusterCond.Status).To(Equal(metav1.ConditionFalse))
				g.Expect(clusterCond.Reason).To(Equal(v1alpha1.TenantReasonNotFound))
				g.Expect(tenant.Status.StorageClasses).To(Equal([]v1alpha1.ResolvedStorageClass{
					{Name: "remote-live-watch-csp-sc", Tier: "csp-live-watch-gold"},
				}))
			}, 10*time.Second, 100*time.Millisecond).Should(Succeed())
		})
	})
})

var _ = Describe("CaaS deprovisioning without backend connections", func() {
	It("continues polling an active deprovision job", func() {
		jobs := []v1alpha1.JobStatus{{
			JobID: "cluster-storage-deprovision",
			Type:  v1alpha1.JobTypeDeprovision,
			State: v1alpha1.JobStateRunning,
		}}
		Expect(shouldSkipCaaSDeprovisioningWithoutConnections(context.Background(), jobs)).To(BeFalse())
	})

	It("skips deprovisioning when no job is active", func() {
		Expect(shouldSkipCaaSDeprovisioningWithoutConnections(context.Background(), nil)).To(BeTrue())
	})
})
