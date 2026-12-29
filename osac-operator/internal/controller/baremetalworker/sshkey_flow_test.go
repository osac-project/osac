/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package baremetalworker

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const sshFlowKeyMaterial = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

// stubWorkerSecretsClient resolves any requested ID to fixed material or an error.
type stubWorkerSecretsClient struct {
	id           string
	key          string
	err          error
	listErr      error
	listResponse *privatev1.SecretsListResponse
	getResponse  *privatev1.SecretsGetResponse
	filters      []string
	requests     []string
}

func (s *stubWorkerSecretsClient) List(_ context.Context, in *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
	s.filters = append(s.filters, in.GetFilter())
	if s.listErr != nil {
		return nil, s.listErr
	}
	if s.listResponse != nil {
		return s.listResponse, nil
	}
	if s.getResponse != nil && s.getResponse.GetObject() != nil {
		return privatev1.SecretsListResponse_builder{
			Size: 1, Total: 1, Items: []*privatev1.Secret{s.getResponse.GetObject()},
		}.Build(), nil
	}
	if s.id == "" {
		return privatev1.SecretsListResponse_builder{}.Build(), nil
	}
	return privatev1.SecretsListResponse_builder{
		Size: 1, Total: 1, Items: []*privatev1.Secret{privatev1.Secret_builder{
			Id: s.id, Metadata: privatev1.Metadata_builder{Name: "flow-key", Tenant: "tenant"}.Build(),
		}.Build()},
	}.Build(), nil
}

func (s *stubWorkerSecretsClient) Get(_ context.Context, in *privatev1.SecretsGetRequest, _ ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	s.requests = append(s.requests, in.GetId())
	if s.err != nil {
		return nil, s.err
	}
	if s.getResponse != nil {
		return s.getResponse, nil
	}
	return privatev1.SecretsGetResponse_builder{
		Object: privatev1.Secret_builder{
			Id: in.GetId(),
			Metadata: privatev1.Metadata_builder{
				Name: "flow-key", Tenant: "tenant",
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte(s.key)},
		}.Build(),
	}.Build(), nil
}

func sshFlowHarness(clusterSSHKey *privatev1.SecretReference, orderSSHKey *v1alpha1.FulfillmentSecretReference) (*Reconciler, *nodeSetClient, *v1alpha1.ClusterOrder, *privatev1.Cluster) {
	GinkgoHelper()
	scheme := runtime.NewScheme()
	Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	co := &v1alpha1.ClusterOrder{
		Name:      "ssh-flow",
		Namespace: "test",
		Labels:    map[string]string{clusterOrderIDLabel: "ssh-flow-cluster"},
		Annotations: map[string]string{
			"osac.openshift.io/tenant": "tenant",
		}, Spec: v1alpha1.ClusterOrderSpec{
			NodeRequests: []v1alpha1.NodeRequest{nodeRequest("standard", 1)},
			SSHKey:       orderSSHKey,
		}}
	kube := clientfake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(co).WithObjects(co).Build()
	fc := &nodeSetClient{kube: kube, order: client.ObjectKeyFromObject(co)}
	cluster := privatev1.Cluster_builder{
		Id:       "ssh-flow-cluster",
		Metadata: privatev1.Metadata_builder{Tenant: "tenant", Project: "proj"}.Build(),
		Spec:     privatev1.ClusterSpec_builder{SshKey: clusterSSHKey}.Build(),
	}.Build()
	fc.cluster = cluster
	r := &Reconciler{Client: kube, apiReader: kube, scheme: scheme, fulfillment: fc, recorder: events.NewFakeRecorder(100)}
	return r, fc, co, cluster
}

var _ = Describe("Cluster SSH key reference flow", func() {
	Describe("resolveClusterSSHAuthorizedKey", func() {
		It("resolves the registered Secret material for the order tenant", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubWorkerSecretsClient{id: "key-id", key: sshFlowKeyMaterial}
			r.SetSecretsClient(secrets)

			key, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).NotTo(HaveOccurred())
			Expect(key).To(Equal(sshFlowKeyMaterial))
			Expect(secrets.requests).To(ConsistOf("key-id"))
		})

		It("trims whitespace from the registered public key", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubWorkerSecretsClient{id: "key-id", key: "\n  " + sshFlowKeyMaterial + " \r\n"}
			r.SetSecretsClient(secrets)

			key, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).NotTo(HaveOccurred())
			Expect(key).To(Equal(sshFlowKeyMaterial))
		})

		It("resolves a protected full reference with the shared owner-scoped resolver", func() {
			secret := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "flow-key", Tenant: "tenant", Project: "system.keys",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(sshFlowKeyMaterial)},
			}.Build()
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{
					Id: "key-id", Name: "flow-key", Project: "system.keys",
				}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubWorkerSecretsClient{
				listResponse: privatev1.SecretsListResponse_builder{
					Size: 1, Total: 1, Items: []*privatev1.Secret{secret},
				}.Build(),
				getResponse: privatev1.SecretsGetResponse_builder{Object: secret}.Build(),
			}
			r.SetSecretsClient(secrets)

			key, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).NotTo(HaveOccurred())
			Expect(key).To(Equal(sshFlowKeyMaterial))
			Expect(secrets.filters).To(ConsistOf(`this.metadata.tenant == "tenant" && this.metadata.project == "system.keys" && this.metadata.name == "flow-key"`))
			Expect(secrets.requests).To(ConsistOf("key-id"))
		})

		It("does not fetch a protected Secret when owner-scoped metadata does not match", func() {
			foreign := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "flow-key", Tenant: "another-tenant", Project: "system.keys",
				}.Build(),
			}.Build()
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{
					Id: "key-id", Name: "flow-key", Project: "system.keys",
				}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubWorkerSecretsClient{listResponse: privatev1.SecretsListResponse_builder{
				Size: 1, Total: 1, Items: []*privatev1.Secret{foreign},
			}.Build()}
			r.SetSecretsClient(secrets)

			_, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).To(HaveOccurred())
			Expect(secrets.requests).To(BeEmpty())
		})

		It("rejects an ID-only reference to a protected Secret before fetching its value", func() {
			protected := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "flow-key", Tenant: "tenant", Project: "system.keys",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(sshFlowKeyMaterial)},
			}.Build()
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubWorkerSecretsClient{getResponse: privatev1.SecretsGetResponse_builder{
				Object: protected,
			}.Build()}
			r.SetSecretsClient(secrets)

			_, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).To(MatchError(ContainSubstring("requires a full reference")))
			Expect(secrets.filters).To(ConsistOf(`this.id == "key-id" && this.metadata.tenant == "tenant"`))
			Expect(secrets.requests).To(BeEmpty())
		})

		It("keeps an omitted project scoped to the tenant default project", func() {
			defaultProjectSecret := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "flow-key", Tenant: "tenant",
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
				Data: map[string][]byte{"public_key": []byte(sshFlowKeyMaterial)},
			}.Build()
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubWorkerSecretsClient{getResponse: privatev1.SecretsGetResponse_builder{
				Object: defaultProjectSecret,
			}.Build()}
			r.SetSecretsClient(secrets)

			key, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).NotTo(HaveOccurred())
			Expect(key).To(Equal(sshFlowKeyMaterial))
			Expect(secrets.requests).To(ConsistOf("key-id"))
		})

		It("rejects an omitted project when the Secret belongs to another project", func() {
			projectSecret := privatev1.Secret_builder{
				Id: "key-id",
				Metadata: privatev1.Metadata_builder{
					Name: "flow-key", Tenant: "tenant", Project: "project-a",
				}.Build(),
			}.Build()
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			secrets := &stubWorkerSecretsClient{getResponse: privatev1.SecretsGetResponse_builder{
				Object: projectSecret,
			}.Build()}
			r.SetSecretsClient(secrets)

			_, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).To(MatchError(ContainSubstring("selected project")))
			Expect(secrets.requests).To(BeEmpty())
		})

		It("returns an empty key when the Cluster has no reference", func() {
			r, _, co, cluster := sshFlowHarness(nil, nil)
			r.SetSecretsClient(&stubWorkerSecretsClient{})

			key, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).NotTo(HaveOccurred())
			Expect(key).To(BeEmpty())
		})

		It("fails when the Secret cannot be resolved", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "missing-key"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "missing-key"})
			r.SetSecretsClient(&stubWorkerSecretsClient{id: "missing-key", err: status.Error(codes.NotFound, "missing-key not found")})

			_, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).To(MatchError(ContainSubstring("missing-key")))
			Expect(err.Error()).NotTo(ContainSubstring(sshFlowKeyMaterial))
		})

		It("fails when the resolved Secret has no public key", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "empty-key"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "empty-key"})
			r.SetSecretsClient(&stubWorkerSecretsClient{id: "empty-key", key: " \r\n\t"})

			_, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).To(MatchError(ContainSubstring("empty-key")))
		})

		It("rejects malformed public-key data without including it in the error", func() {
			const malformed = "not-a-valid-public-key"
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "invalid-key"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "invalid-key"})
			r.SetSecretsClient(&stubWorkerSecretsClient{id: "invalid-key", key: malformed})

			_, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).To(MatchError(ContainSubstring("invalid-key")))
			Expect(err.Error()).NotTo(ContainSubstring(malformed))
		})

		It("fails when no Secrets client is configured", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})

			_, err := r.resolveClusterSSHAuthorizedKey(context.Background(), co, cluster)
			Expect(err).To(MatchError(ContainSubstring("not configured")))
		})
	})

	Describe("buildInfraEnv", func() {
		It("materializes the resolved key into sshAuthorizedKey", func() {
			r, _, co, _ := sshFlowHarness(nil, nil)

			infraEnv, err := r.buildInfraEnv(co, co.Name+infraEnvNameSuffix, sshFlowKeyMaterial)
			Expect(err).NotTo(HaveOccurred())
			key, found, err := unstructuredString(infraEnv.Object, "spec", "sshAuthorizedKey")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue())
			Expect(key).To(Equal(sshFlowKeyMaterial))
		})

		It("omits sshAuthorizedKey when no key was resolved", func() {
			r, _, co, _ := sshFlowHarness(nil, nil)

			infraEnv, err := r.buildInfraEnv(co, co.Name+infraEnvNameSuffix, "")
			Expect(err).NotTo(HaveOccurred())
			_, found, err := unstructuredString(infraEnv.Object, "spec", "sshAuthorizedKey")
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeFalse())
		})
	})

	Describe("buildBMICreateRequest", func() {
		It("carries the canonical reference with its project and no inline key", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id", Name: "key-name", Project: "proj"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})

			request, err := bareMetalWorkerAdapter{networkingEnabled: r.NetworkingProvisioningEnabled}.buildBMICreateRequest(workerCreateParams{
				Order: co, Cluster: cluster, NodeRequest: co.Spec.NodeRequests[0], Name: "worker-slot-1", Ignition: "{}",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(request.GetSpec().GetSshKey()).NotTo(BeNil())
			Expect(request.GetSpec().GetSshKey().GetId()).To(Equal("key-id"))
			Expect(request.GetSpec().GetSshKey().GetName()).To(Equal("key-name"))
			Expect(request.GetSpec().GetSshKey().GetProject()).To(Equal("proj"))
			Expect(request.GetSpec().GetSshKey()).NotTo(BeIdenticalTo(cluster.GetSpec().GetSshKey()),
				"the reference must be cloned, not aliased")
			Expect(request.GetMetadata().GetAnnotations()).To(HaveKeyWithValue(
				clusterAPIIDAnnotation, cluster.GetId()),
				"the worker create must identify its owning Cluster so Fulfillment validates it")
		})

		It("rejects a worker when the stored Cluster has no owner tenant", func() {
			r, _, co, _ := sshFlowHarness(nil, nil)
			cluster := privatev1.Cluster_builder{
				Metadata: privatev1.Metadata_builder{}.Build(),
			}.Build()

			_, err := (bareMetalWorkerAdapter{networkingEnabled: r.NetworkingProvisioningEnabled}).buildBMICreateRequest(workerCreateParams{
				Order: co, Cluster: cluster, NodeRequest: co.Spec.NodeRequests[0], Name: "worker-slot-1", Ignition: "{}",
			})
			Expect(err).To(MatchError(ContainSubstring("stored Cluster has no owner tenant")))
		})

		It("omits the reference when the Cluster has none", func() {
			r, _, co, cluster := sshFlowHarness(nil, nil)

			request, err := bareMetalWorkerAdapter{networkingEnabled: r.NetworkingProvisioningEnabled}.buildBMICreateRequest(workerCreateParams{
				Order: co, Cluster: cluster, NodeRequest: co.Spec.NodeRequests[0], Name: "worker-slot-1", Ignition: "{}",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(request.GetSpec().GetSshKey()).To(BeNil())
		})

		It("uses the Cluster reference without depending on the order projection", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "rotated-key"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "stale-key"})

			request, err := bareMetalWorkerAdapter{networkingEnabled: r.NetworkingProvisioningEnabled}.buildBMICreateRequest(workerCreateParams{
				Order: co, Cluster: cluster, NodeRequest: co.Spec.NodeRequests[0], Name: "worker-slot-1", Ignition: "{}",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(request.GetSpec().GetSshKey().GetId()).To(Equal("rotated-key"))
		})

		It("canonicalizes legacy name-valued order network references", func() {
			r, _, co, cluster := sshFlowHarness(nil, nil)
			r.NetworkingProvisioningEnabled = true
			cluster.GetSpec().SetNetworkAttachment(privatev1.ClusterNetworkAttachment_builder{
				Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-id", Name: "subnet-name"}.Build(),
				SecurityGroups: []*privatev1.SecurityGroupLocalReference{
					privatev1.SecurityGroupLocalReference_builder{Id: "sg-id", Name: "sg-name"}.Build(),
				},
			}.Build())
			co.Spec.NetworkAttachment = &v1alpha1.ClusterNetworkAttachment{
				SubnetRef: "subnet-name", SecurityGroupRefs: []string{"sg-name"},
			}
			co.Spec.NodeRequests[0].BareMetal.FabricInterface = "fabric0"

			request, err := bareMetalWorkerAdapter{networkingEnabled: r.NetworkingProvisioningEnabled}.buildBMICreateRequest(workerCreateParams{
				Order: co, Cluster: cluster, NodeRequest: co.Spec.NodeRequests[0], Name: "worker-slot-1", Ignition: "{}",
			})
			Expect(err).NotTo(HaveOccurred())
			attachment := request.GetSpec().GetNetworkAttachments()[0]
			Expect(attachment.GetSubnet().GetId()).To(Equal("subnet-id"))
			Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-id"))
		})

		It("prefers a security group id over a group named like it", func() {
			r, _, co, cluster := sshFlowHarness(nil, nil)
			r.NetworkingProvisioningEnabled = true
			cluster.GetSpec().SetNetworkAttachment(privatev1.ClusterNetworkAttachment_builder{
				Subnet: privatev1.SubnetLocalReference_builder{Id: "subnet-id", Name: "subnet-name"}.Build(),
				SecurityGroups: []*privatev1.SecurityGroupLocalReference{
					privatev1.SecurityGroupLocalReference_builder{Id: "shadow-id", Name: "sg-real-id"}.Build(),
					privatev1.SecurityGroupLocalReference_builder{Id: "sg-real-id", Name: "sg-real"}.Build(),
				},
			}.Build())
			co.Spec.NetworkAttachment = &v1alpha1.ClusterNetworkAttachment{
				SubnetRef: "subnet-name", SecurityGroupRefs: []string{"sg-real-id"},
			}
			co.Spec.NodeRequests[0].BareMetal.FabricInterface = "fabric0"

			request, err := bareMetalWorkerAdapter{networkingEnabled: r.NetworkingProvisioningEnabled}.buildBMICreateRequest(workerCreateParams{
				Order: co, Cluster: cluster, NodeRequest: co.Spec.NodeRequests[0], Name: "worker-slot-1", Ignition: "{}",
			})
			Expect(err).NotTo(HaveOccurred())
			attachment := request.GetSpec().GetNetworkAttachments()[0]
			Expect(attachment.GetSecurityGroups()[0].GetId()).To(Equal("sg-real-id"),
				"a group named like another group's id must not shadow it")
		})
	})

	Describe("createMissingInfraEnv", func() {
		It("holds InfraEnv creation with a recoverable condition when the Secret is missing", func() {
			r, _, co, _ := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "missing-key"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "missing-key"})
			secrets := &stubWorkerSecretsClient{id: "missing-key", err: status.Error(codes.NotFound, "missing-key not found")}
			r.SetSecretsClient(secrets)
			// The pull secret must resolve so the SSH key is the only blocker.
			co.Spec.PullSecret = `{"auths":{}}`

			ctx := context.Background()
			co.Finalizers = []string{bmWorkerFinalizer}
			Expect(r.Update(ctx, co)).To(Succeed())
			for range 2 {
				result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(co)})
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(sshKeyResolutionRetry))
			}

			// The condition is persisted on the stored order; read it back.
			stored := &v1alpha1.ClusterOrder{}
			Expect(r.Get(context.Background(), client.ObjectKeyFromObject(co), stored)).To(Succeed())
			cond := conditionOfType(stored, v1alpha1.ConditionInfraEnvReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(v1alpha1.ReasonSSHKeyResolutionPending))
			Expect(cond.Message).To(ContainSubstring("missing-key"))
			Expect(cond.Message).NotTo(ContainSubstring(sshFlowKeyMaterial))

			secrets.err = status.Error(codes.PermissionDenied, "read denied")
			res, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(co)})
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			Expect(res.IsZero()).To(BeTrue())

			secrets.err = nil // An existing Secret still has no key data.
			r.Client = &bmiConflictClient{Client: r.Client, beforePatch: func() {}}
			res, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(co)})
			Expect(apierrors.IsConflict(err)).To(BeTrue(), "must not swallow a failed pending-condition write")
			Expect(res.IsZero()).To(BeTrue())
		})

		It("creates the InfraEnv with the resolved key when the Secret resolves", func() {
			r, _, co, cluster := sshFlowHarness(
				privatev1.SecretReference_builder{Id: "key-id"}.Build(),
				&v1alpha1.FulfillmentSecretReference{ID: "key-id"})
			r.SetSecretsClient(&stubWorkerSecretsClient{id: "key-id", key: sshFlowKeyMaterial})
			co.Spec.PullSecret = `{"auths":{}}`

			_, result, created, err := r.createMissingInfraEnv(context.Background(), co, cluster)
			Expect(err).NotTo(HaveOccurred())
			Expect(created).To(BeTrue())
			Expect(result.RequeueAfter).To(Equal(infraEnvRequeueInterval))
		})
	})

})

func unstructuredString(obj map[string]any, fields ...string) (string, bool, error) {
	current := obj
	for i, field := range fields {
		if i == len(fields)-1 {
			value, ok := current[field]
			if !ok {
				return "", false, nil
			}
			str, ok := value.(string)
			if !ok {
				return "", false, errors.New("field is not a string")
			}
			return str, true, nil
		}
		next, ok := current[field].(map[string]any)
		if !ok {
			return "", false, nil
		}
		current = next
	}
	return "", false, nil
}

func conditionOfType(co *v1alpha1.ClusterOrder, conditionType string) *metav1.Condition {
	for i := range co.Status.Conditions {
		if co.Status.Conditions[i].Type == conditionType {
			return &co.Status.Conditions[i]
		}
	}
	return nil
}

var _ = Describe("SSH-key client compatibility", func() {
	It("satisfies the worker SecretsClient seam", func() {
		var _ SecretsClient = &stubWorkerSecretsClient{}
	})
})
