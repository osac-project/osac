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
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var _ = Describe("reconcileAutoExternalIPCleanup", func() {
	const (
		networkingNS = "default"
		clusterUUID  = "test-cluster-uuid"
		pollInterval = 50 * time.Millisecond
	)

	ctx := context.Background()

	newReconciler := func(networkingNamespace string, indexedObjects ...client.Object) *ClusterOrderReconciler {
		for _, obj := range indexedObjects {
			waitForIndexedClientObject(obj)
		}
		return &ClusterOrderReconciler{
			Client:              autoExternalIPCleanupTestClient(),
			apiReader:           k8sClient,
			NetworkingNamespace: networkingNamespace,
			StatusPollInterval:  pollInterval,
		}
	}

	newClusterOrder := func(uuid string) *v1alpha1.ClusterOrder {
		labels := map[string]string{}
		if uuid != "" {
			labels[osacClusterOrderIDLabel] = uuid
		}
		return &v1alpha1.ClusterOrder{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "test-co-",
				Namespace:    networkingNS,
				Labels:       labels,
			},
			Spec: v1alpha1.ClusterOrderSpec{TemplateID: "t"},
		}
	}

	newAutoEIA := func(clusterID string) *v1alpha1.ExternalIPAttachment {
		clusterIDCopy := clusterID
		ep := v1alpha1.ExternalIPAttachmentTargetEndpointAPI
		return &v1alpha1.ExternalIPAttachment{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "test-eia-",
				Namespace:    networkingNS,
				Labels: map[string]string{
					autoProvisionedLabel:    labelValueTrue,
					autoProvisionedForLabel: clusterID,
				},
			},
			Spec: v1alpha1.ExternalIPAttachmentSpec{
				ExternalIP:     "test-eip",
				Cluster:        &clusterIDCopy,
				TargetEndpoint: &ep,
			},
		}
	}

	newAutoEIP := func(clusterID string) *v1alpha1.ExternalIP {
		return &v1alpha1.ExternalIP{
			ObjectMeta: metav1.ObjectMeta{
				GenerateName: "test-eip-",
				Namespace:    networkingNS,
				Labels: map[string]string{
					autoProvisionedLabel:    "true",
					autoProvisionedForLabel: clusterID,
				},
			},
			Spec: v1alpha1.ExternalIPSpec{
				Pool: "test-pool",
			},
		}
	}

	listEIAs := func() []v1alpha1.ExternalIPAttachment {
		list := &v1alpha1.ExternalIPAttachmentList{}
		ExpectWithOffset(1, k8sClient.List(ctx, list, client.InNamespace(networkingNS))).To(Succeed())
		return list.Items
	}

	listEIPs := func() []v1alpha1.ExternalIP {
		list := &v1alpha1.ExternalIPList{}
		ExpectWithOffset(1, k8sClient.List(ctx, list, client.InNamespace(networkingNS))).To(Succeed())
		return list.Items
	}

	cleanupEIAs := func() {
		list := &v1alpha1.ExternalIPAttachmentList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(networkingNS))).To(Succeed())
		for i := range list.Items {
			_ = k8sClient.Delete(ctx, &list.Items[i])
		}
	}

	cleanupEIPs := func() {
		list := &v1alpha1.ExternalIPList{}
		Expect(k8sClient.List(ctx, list, client.InNamespace(networkingNS))).To(Succeed())
		for i := range list.Items {
			_ = k8sClient.Delete(ctx, &list.Items[i])
		}
	}

	AfterEach(func() {
		cleanupEIAs()
		cleanupEIPs()
		Eventually(func() bool {
			attachments := &v1alpha1.ExternalIPAttachmentList{}
			addresses := &v1alpha1.ExternalIPList{}
			return indexedClient.List(ctx, attachments, client.InNamespace(networkingNS)) == nil &&
				indexedClient.List(ctx, addresses, client.InNamespace(networkingNS)) == nil &&
				len(attachments.Items) == 0 && len(addresses.Items) == 0
		}).WithTimeout(5 * time.Second).Should(BeTrue())
	})

	It("holds ClusterOrder teardown until current-marker attachments and addresses finish deletion", func() {
		co := newClusterOrder(clusterUUID)
		co.Finalizers = []string{osacFinalizer}
		Expect(k8sClient.Create(ctx, co)).To(Succeed())
		DeferCleanup(func() {
			stored := &v1alpha1.ClusterOrder{}
			if k8sClient.Get(ctx, client.ObjectKeyFromObject(co), stored) == nil {
				stored.Finalizers = nil
				Expect(k8sClient.Update(ctx, stored)).To(Succeed())
			}
		})

		eia := newAutoEIA(clusterUUID)
		eia.Labels = map[string]string{
			autoCreatedLabel: labelValueTrue,
		}
		eia.Finalizers = []string{"test.provider/detach"}
		Expect(k8sClient.Create(ctx, eia)).To(Succeed())
		eip := newAutoEIP(clusterUUID)
		eip.Labels = map[string]string{
			autoCreatedLabel:    labelValueTrue,
			autoCreatedForLabel: clusterUUID,
		}
		eip.Finalizers = []string{"test.provider/release"}
		Expect(k8sClient.Create(ctx, eip)).To(Succeed())

		Expect(k8sClient.Delete(ctx, co)).To(Succeed())
		r := newReconciler(networkingNS, eia, eip)
		key := types.NamespacedName{Name: co.Name, Namespace: co.Namespace}
		reconcile := func() ctrl.Result {
			result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			Expect(err).NotTo(HaveOccurred())
			return result
		}
		assertParentHeld := func() {
			stored := &v1alpha1.ClusterOrder{}
			Expect(k8sClient.Get(ctx, key, stored)).To(Succeed())
			Expect(stored.Finalizers).To(ContainElement(osacFinalizer))
		}

		Expect(reconcile().RequeueAfter).To(Equal(pollInterval))
		assertParentHeld()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eia), eia)).To(Succeed())
		Expect(eia.DeletionTimestamp).To(BeNil())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eip), eip)).To(Succeed())
		Expect(eip.DeletionTimestamp).To(BeNil())

		Expect(reconcile().RequeueAfter).To(Equal(pollInterval))
		assertParentHeld()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eip), eip)).To(Succeed())
		Expect(eip.DeletionTimestamp).To(BeNil())

		// Fulfillment requests the child deletes in dependency order.
		Expect(k8sClient.Delete(ctx, eia)).To(Succeed())
		Expect(reconcile().RequeueAfter).To(Equal(pollInterval))
		assertParentHeld()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eip), eip)).To(Succeed())
		Expect(eip.DeletionTimestamp).To(BeNil())

		currentEIA := &v1alpha1.ExternalIPAttachment{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eia), currentEIA)).To(Succeed())
		currentEIA.Finalizers = nil
		Expect(k8sClient.Update(ctx, currentEIA)).To(Succeed())
		waitForIndexedClientObjectGone(currentEIA)
		Expect(reconcile().RequeueAfter).To(Equal(pollInterval))
		assertParentHeld()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eip), eip)).To(Succeed())
		Expect(eip.DeletionTimestamp).To(BeNil())

		Expect(k8sClient.Delete(ctx, eip)).To(Succeed())
		Expect(reconcile().RequeueAfter).To(Equal(pollInterval))
		assertParentHeld()
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eip), eip)).To(Succeed())
		Expect(eip.DeletionTimestamp).NotTo(BeNil())

		Expect(reconcile().RequeueAfter).To(Equal(pollInterval))
		assertParentHeld()
		currentEIP := &v1alpha1.ExternalIP{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eip), currentEIP)).To(Succeed())
		currentEIP.Finalizers = nil
		Expect(k8sClient.Update(ctx, currentEIP)).To(Succeed())
		waitForIndexedClientObjectGone(currentEIP)
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
		getErr := k8sClient.Get(ctx, key, &v1alpha1.ClusterOrder{})
		Expect(apierrors.IsNotFound(getErr)).To(BeTrue())
	})

	It("preserves deletion when a stale provisioning reconcile writes Ready", func() {
		co := newClusterOrder(clusterUUID)
		co.Finalizers = []string{osacFinalizer}
		co.Status.Phase = v1alpha1.ClusterOrderPhaseProgressing
		Expect(k8sClient.Create(ctx, co)).To(Succeed())
		DeferCleanup(func() {
			stored := &v1alpha1.ClusterOrder{}
			if k8sClient.Get(ctx, client.ObjectKeyFromObject(co), stored) == nil {
				stored.Finalizers = nil
				Expect(k8sClient.Update(ctx, stored)).To(Succeed())
			}
		})
		Expect(k8sClient.Delete(ctx, co)).To(Succeed())

		r := &ClusterOrderReconciler{Client: k8sClient, apiReader: k8sClient}
		_, err := r.patchStatusWithRetry(ctx, client.ObjectKeyFromObject(co), v1alpha1.ClusterOrderStatus{
			Phase: v1alpha1.ClusterOrderPhaseReady,
			ProvisioningJobs: []v1alpha1.JobStatus{{
				JobID:     "provider-create",
				Type:      v1alpha1.JobTypeProvision,
				Timestamp: metav1.Now(),
				State:     v1alpha1.JobStateRunning,
			}},
			Conditions: []metav1.Condition{
				{Type: v1alpha1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonReady},
				{Type: v1alpha1.ConditionDeleting, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonAsExpected},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		latest := &v1alpha1.ClusterOrder{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(co), latest)).To(Succeed())
		Expect(latest.Status.Phase).To(Equal(v1alpha1.ClusterOrderPhaseDeleting))
		Expect(latest.Status.ProvisioningJobs).To(HaveLen(1))
		var deleting *metav1.Condition
		for i := range latest.Status.Conditions {
			if latest.Status.Conditions[i].Type == v1alpha1.ConditionDeleting {
				deleting = &latest.Status.Conditions[i]
				break
			}
		}
		Expect(deleting).NotTo(BeNil())
		Expect(deleting.Status).To(Equal(metav1.ConditionTrue))
		Expect(latest.GetFinalizers()).To(ContainElement(osacFinalizer))
	})

	Context("no-op cases", func() {
		It("returns done=true when NetworkingNamespace is empty", func() {
			r := newReconciler("")
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())
		})

		It("returns done=true when ClusterOrder has no UUID label", func() {
			r := newReconciler(networkingNS)
			co := newClusterOrder("")
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())
		})

		It("returns done=true when no auto-provisioned resources exist", func() {
			r := newReconciler(networkingNS)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())
		})
	})

	Context("ExternalIPAttachment cleanup", func() {
		It("waits for Fulfillment to delete auto-provisioned EIAs targeting this cluster", func() {
			eia := newAutoEIA(clusterUUID)
			Expect(k8sClient.Create(ctx, eia)).To(Succeed())

			r := newReconciler(networkingNS, eia)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeFalse())
			Expect(result.RequeueAfter).To(Equal(pollInterval))

			// Fulfillment owns the record and must request its deletion.
			remaining := listEIAs()
			Expect(remaining).To(HaveLen(1))
			Expect(remaining[0].DeletionTimestamp).To(BeNil())
		})

		It("does not delete EIAs targeting a different cluster", func() {
			otherEIA := newAutoEIA("different-uuid")
			Expect(k8sClient.Create(ctx, otherEIA)).To(Succeed())

			r := newReconciler(networkingNS, otherEIA)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())

			// Other cluster's EIA must not be deleted
			remaining := listEIAs()
			Expect(remaining).To(HaveLen(1))
			Expect(remaining[0].DeletionTimestamp).To(BeNil())
		})

		It("does not delete EIAs without the auto-provisioned label", func() {
			clusterIDCopy := clusterUUID
			ep := v1alpha1.ExternalIPAttachmentTargetEndpointAPI
			manualEIA := &v1alpha1.ExternalIPAttachment{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "manual-eia-",
					Namespace:    networkingNS,
				},
				Spec: v1alpha1.ExternalIPAttachmentSpec{
					ExternalIP:     "test-eip",
					Cluster:        &clusterIDCopy,
					TargetEndpoint: &ep,
				},
			}
			Expect(k8sClient.Create(ctx, manualEIA)).To(Succeed())

			r := newReconciler(networkingNS, manualEIA)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())

			remaining := listEIAs()
			Expect(remaining).To(HaveLen(1))
			Expect(remaining[0].DeletionTimestamp).To(BeNil())
		})
	})

	Context("ExternalIP cleanup", func() {
		It("waits for Fulfillment to delete auto-provisioned EIPs for this cluster", func() {
			eip := newAutoEIP(clusterUUID)
			Expect(k8sClient.Create(ctx, eip)).To(Succeed())

			r := newReconciler(networkingNS, eip)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeFalse())
			Expect(result.RequeueAfter).To(Equal(pollInterval))

			remaining := listEIPs()
			Expect(remaining).To(HaveLen(1))
			Expect(remaining[0].DeletionTimestamp).To(BeNil())
		})

		It("does not delete EIPs labeled for a different cluster", func() {
			eip := newAutoEIP("different-uuid")
			Expect(k8sClient.Create(ctx, eip)).To(Succeed())

			r := newReconciler(networkingNS, eip)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())

			remaining := listEIPs()
			Expect(remaining).To(HaveLen(1))
			Expect(remaining[0].DeletionTimestamp).To(BeNil())
		})

		It("does not match an owner ID from the other marker generation", func() {
			eips := []*v1alpha1.ExternalIP{
				{
					ObjectMeta: metav1.ObjectMeta{
						GenerateName: "cross-generation-current-eip-",
						Namespace:    networkingNS,
						Labels: map[string]string{
							autoCreatedLabel:        labelValueTrue,
							autoCreatedForLabel:     "different-uuid",
							autoProvisionedForLabel: clusterUUID,
						},
					},
					Spec: v1alpha1.ExternalIPSpec{Pool: "test-pool"},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						GenerateName: "cross-generation-legacy-eip-",
						Namespace:    networkingNS,
						Labels: map[string]string{
							autoCreatedForLabel:     clusterUUID,
							autoProvisionedLabel:    labelValueTrue,
							autoProvisionedForLabel: "different-uuid",
						},
					},
					Spec: v1alpha1.ExternalIPSpec{Pool: "test-pool"},
				},
			}
			for _, eip := range eips {
				Expect(k8sClient.Create(ctx, eip)).To(Succeed())
			}

			indexedObjects := make([]client.Object, 0, len(eips))
			for _, eip := range eips {
				indexedObjects = append(indexedObjects, eip)
			}
			r := newReconciler(networkingNS, indexedObjects...)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())

			for _, eip := range eips {
				remaining := &v1alpha1.ExternalIP{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(eip), remaining)).To(Succeed())
				Expect(remaining.DeletionTimestamp).To(BeNil())
			}
		})
	})

	Context("phased ordering", func() {
		It("waits for Fulfillment to remove EIAs and EIPs in dependency order", func() {
			eia := newAutoEIA(clusterUUID)
			Expect(k8sClient.Create(ctx, eia)).To(Succeed())
			eip := newAutoEIP(clusterUUID)
			Expect(k8sClient.Create(ctx, eip)).To(Succeed())

			r := newReconciler(networkingNS, eia, eip)
			co := newClusterOrder(clusterUUID)

			// The controller only observes Fulfillment-owned child deletion.
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeFalse())
			Expect(result.RequeueAfter).To(Equal(pollInterval))

			// Neither child is deleted by the operator.
			eiaList := listEIAs()
			Expect(eiaList).To(HaveLen(1))
			Expect(eiaList[0].DeletionTimestamp).To(BeNil())
			eipList := listEIPs()
			Expect(eipList).To(HaveLen(1))
			Expect(eipList[0].DeletionTimestamp).To(BeNil())

			Expect(k8sClient.Delete(ctx, &eiaList[0])).To(Succeed())
			currentEIA := &v1alpha1.ExternalIPAttachment{}
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(&eiaList[0]), currentEIA); err == nil {
				currentEIA.Finalizers = nil
				Expect(k8sClient.Update(ctx, currentEIA)).To(Succeed())
				waitForIndexedClientObjectGone(currentEIA)
			} else {
				Expect(apierrors.IsNotFound(err)).To(BeTrue())
				waitForIndexedClientObjectGone(&eiaList[0])
			}
			done, result, err = r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeFalse())
			Expect(result.RequeueAfter).To(Equal(pollInterval))
			Expect(k8sClient.Delete(ctx, &eipList[0])).To(Succeed())
			currentEIP := &v1alpha1.ExternalIP{}
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(&eipList[0]), currentEIP); err == nil {
				currentEIP.Finalizers = nil
				Expect(k8sClient.Update(ctx, currentEIP)).To(Succeed())
				waitForIndexedClientObjectGone(currentEIP)
			} else {
				Expect(apierrors.IsNotFound(err)).To(BeTrue())
				waitForIndexedClientObjectGone(&eipList[0])
			}

			done, result, err = r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())
		})

		It("returns done=true when both EIAs and EIPs are gone", func() {
			r := newReconciler(networkingNS)
			co := newClusterOrder(clusterUUID)
			done, result, err := r.reconcileAutoExternalIPCleanup(ctx, co)
			Expect(err).NotTo(HaveOccurred())
			Expect(done).To(BeTrue())
			Expect(result.RequeueAfter).To(BeZero())
		})
	})
})
