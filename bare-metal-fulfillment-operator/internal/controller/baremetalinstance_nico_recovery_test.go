/*
Copyright 2026.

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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/management"
	op "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/pkg/provisioning"
)

type recoverySite struct {
	mu                                 sync.Mutex
	labels                             map[string]string
	allocation                         string
	status                             string
	sanitized                          bool
	powerWrites, releases, otherWrites int
}

func (s *recoverySite) transition(status, allocation string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sanitized = s.status == "Cleaning" && status == "Ready"
	s.status, s.allocation = status, allocation
}

func (s *recoverySite) verify(owner string, powerWrites, releases int) {
	GinkgoHelper()
	s.mu.Lock()
	defer s.mu.Unlock()
	Expect(s.labels[inventory.NICoClaimLabel]).To(Equal(owner))
	Expect(s.labels["pool"]).To(Equal("sim"))
	Expect(s.powerWrites).To(Equal(powerWrites))
	Expect(s.releases).To(Equal(releases))
	Expect(s.otherWrites).To(BeZero(), "other Machines, Instances and the VPC must be untouched")
}

func (s *recoverySite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	var payload any
	switch r.Method + " " + r.URL.Path {
	case "POST /token":
		payload = map[string]any{"access_token": "test", "expires_in": 300}
	case "GET /v2/org/tenant/nico/machine":
		payload = []any{map[string]any{"id": "host", "labels": s.labels, "status": s.status}}
	case "GET /v2/org/tenant/nico/machine/host":
		payload = map[string]any{
			"id": "host", "siteId": "site", "labels": s.labels, "instanceId": s.allocation, "status": s.status,
			"infrastructureProvider": map[string]string{"org": "provider"},
		}
	case "GET /v2/org/tenant/nico/instance/owned":
		payload = map[string]any{"id": "owned", "labels": s.labels, "status": "Ready"}
	case "PATCH /v2/org/provider/nico/machine/host/power":
		s.powerWrites++
		http.Error(w, "site workflow still running", http.StatusGatewayTimeout)
		return
	case "PATCH /v2/org/tenant/nico/machine/host":
		var patch struct{ Labels map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			http.Error(w, "invalid labels", http.StatusBadRequest)
			return
		}
		s.releases++
		s.labels = patch.Labels
		payload = map[string]any{"id": "host", "labels": s.labels, "status": s.status}
	default:
		if r.Method != http.MethodGet {
			s.otherWrites++
		}
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func recoveryReconciler(endpoint string, jobs provisioning.ProvisioningProvider) *BareMetalInstanceReconciler {
	GinkgoHelper()
	ctx := GinkgoT().Context()
	options := map[string]any{"nico": map[string]any{
		"url": endpoint, "org": "tenant", "siteId": "site", "machinePoolSelector": map[string]string{"pool": "sim"},
		"credentials": map[string]string{"tokenUrl": endpoint + "/token", "clientId": "fixture", "clientSecret": "fixture"},
	}}
	inv, err := inventory.NewNICoClient(ctx, &inventory.Config{HostClass: "nico", Options: options})
	Expect(err).NotTo(HaveOccurred())
	power, err := management.NewNICoManagementClient(ctx, &management.Config{Options: options})
	Expect(err).NotTo(HaveOccurred())
	return NewBareMetalInstanceReconciler(k8sClient, k8sClient.Scheme(), inv, power, jobs, false, 0, 0, 0, 0, 0)
}

func recoveryBMI(ctx context.Context) *v1alpha1.BareMetalInstance {
	GinkgoHelper()
	bmi := &v1alpha1.BareMetalInstance{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "nico-recovery-", Namespace: "default",
			Annotations: map[string]string{"osac.openshift.io/tenant": "test", "osac.openshift.io/owner-reference": "test-owner"},
			Finalizers:  []string{BareMetalInstanceInventoryFinalizer, BareMetalInstanceManagementFinalizer},
		},
		Spec: v1alpha1.BareMetalInstanceSpec{
			ExternalHostID: "host", HostClass: "nico", TemplateID: "osac.templates.bm_host_provisioning",
			Selector:           v1alpha1.HostSelectorSpec{HostSelector: map[string]string{"pool": "sim"}},
			TemplateParameters: `{"imageSourceType":"http-url","imageURL":"https://images.example.test/os","imageChecksum":"abababababababababababababababababababababababababababababababab"}`,
			RunStrategy:        v1alpha1.RunStrategyHalted,
		},
	}
	Expect(k8sClient.Create(ctx, bmi)).To(Succeed())
	DeferCleanup(func(ctx context.Context) {
		latest := &v1alpha1.BareMetalInstance{}
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), latest); err == nil {
			latest.Finalizers = nil
			Expect(k8sClient.Update(ctx, latest)).To(Succeed())
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, latest))).To(Succeed())
		}
	})
	return bmi
}

var _ = Describe("NICo interrupted provisioning and power", func() {
	var (
		bmi    *v1alpha1.BareMetalInstance
		site   *recoverySite
		jobs   *mockProvisioningProvider
		server *httptest.Server

		launches, creates int
	)
	BeforeEach(func(ctx SpecContext) {
		bmi = recoveryBMI(ctx)
		site = &recoverySite{labels: map[string]string{inventory.NICoClaimLabel: string(bmi.UID), "pool": "sim"}, status: "Ready"}
		server = httptest.NewServer(site)
		DeferCleanup(server.Close)
		launches, creates = 0, 0
		jobs = &mockProvisioningProvider{
			triggerProvisionFunc: func(context.Context, client.Object) (*provisioning.ProvisionResult, error) {
				creates++
				return &provisioning.ProvisionResult{JobID: "create", InitialState: op.JobStateRunning}, nil
			},
			getProvisionStatusFunc: func(context.Context, client.Object, string) (provisioning.ProvisionStatus, error) {
				return provisioning.ProvisionStatus{State: op.JobStateRunning}, nil
			},
			triggerDeprovisionFunc: func(context.Context, client.Object, []op.JobStatus) (*provisioning.DeprovisionResult, error) {
				launches++
				return &provisioning.DeprovisionResult{Action: provisioning.DeprovisionTriggered, JobID: "cleanup", BlockDeletionOnFailure: true}, nil
			},
			getDeprovisionStatusFunc: func(context.Context, client.Object, string) (provisioning.ProvisionStatus, error) {
				site.mu.Lock()
				defer site.mu.Unlock()
				state := op.JobStateRunning
				if site.status == "Ready" && site.allocation == "" && site.sanitized {
					state = op.JobStateSucceeded
				}
				return provisioning.ProvisionStatus{State: state}, nil
			},
		}
	})
	reconcile := func(ctx context.Context) {
		GinkgoHelper()
		// A fresh reconciler can only use the job and claim saved in Kubernetes.
		r := recoveryReconciler(server.URL, jobs)
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(bmi)})
		Expect(err).NotTo(HaveOccurred())
	}
	candidate := func(ctx context.Context) *inventory.Host {
		GinkgoHelper()
		inv := recoveryReconciler(server.URL, jobs).InventoryClient
		host, err := inv.FindFreeHost(ctx, map[string]string{"instanceTypeId": "68fd76a2-c95e-4d47-bbbe-792111156cb1"})
		Expect(err).NotTo(HaveOccurred())
		return host
	}
	held := func(ctx context.Context, powerWrites int) {
		GinkgoHelper()
		current := &v1alpha1.BareMetalInstance{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), current)).To(Succeed())
		Expect(current.Spec.ExternalHostID).To(Equal("host"))
		Expect(current.Finalizers).To(ConsistOf(BareMetalInstanceInventoryFinalizer, BareMetalInstanceManagementFinalizer))
		site.verify(string(bmi.UID), powerWrites, 0)
		Expect(candidate(ctx)).To(BeNil())
	}
	release := func(ctx context.Context, powerWrites int) {
		GinkgoHelper()
		site.transition("Cleaning", "")
		reconcile(ctx)
		held(ctx, powerWrites)
		site.transition("Ready", "")

		reconcile(ctx)
		Expect(launches).To(Equal(1))
		site.verify("", powerWrites, 1)
		Expect(candidate(ctx)).To(HaveField("InventoryHostID", "host"))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(bmi), &v1alpha1.BareMetalInstance{}))).To(BeTrue())
	}
	It("retains the claim across a lost create response and late association", func(ctx SpecContext) {
		reconcile(ctx)
		held(ctx, 0)
		reconcile(ctx)
		Expect(creates).To(Equal(1))
		Expect(k8sClient.Delete(ctx, bmi)).To(Succeed())
		reconcile(ctx)
		reconcile(ctx)
		held(ctx, 0)
		site.transition("InUse", "owned")
		reconcile(ctx)
		held(ctx, 0)
		release(ctx, 0)
		Expect(creates).To(Equal(1))
	})
	It("lets NICo finish a timed-out power request during cleanup", func(ctx SpecContext) {
		site.transition("InUse", "owned")
		r := recoveryReconciler(server.URL, jobs)
		_, err := r.reconcilePower(ctx, bmi, &management.PowerStatus{State: management.PowerOn}, logr.Discard())
		Expect(err).To(MatchError(ContainSubstring("504")))
		Expect(bmi.Annotations).To(HaveKey(PendingPowerAnnotation))
		held(ctx, 1)
		Expect(k8sClient.Delete(ctx, bmi)).To(Succeed())
		reconcile(ctx)
		reconcile(ctx)
		held(ctx, 1)
		release(ctx, 1)
	})
})
