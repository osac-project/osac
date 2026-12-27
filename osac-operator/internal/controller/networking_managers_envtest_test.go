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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// The VirtualNetwork controller runs in a real manager here, so the
// registration watch, not the spec, re-queues the waiting VirtualNetwork.
var _ = Describe("Manager registration watch", func() {
	It("re-queues a VirtualNetwork waiting for its managers when the registrations appear", func() {
		h := newNetHarness(true)
		h.managers.Settings.K8sManager = "cudn_evpn"

		managerScheme := runtime.NewScheme()
		Expect(clientgoscheme.AddToScheme(managerScheme)).To(Succeed())
		Expect(v1alpha1.AddToScheme(managerScheme)).To(Succeed())
		localManager, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:  managerScheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
		})
		Expect(err).NotTo(HaveOccurred())
		manager, err := mcmanager.WithMultiCluster(localManager, nil)
		Expect(err).NotTo(HaveOccurred())
		r := &VirtualNetworkReconciler{Client: k8sClient, Engine: h.engine, NetworkingNamespace: h.ns, Managers: h.managers}
		Expect(r.SetupWithManager(manager)).To(Succeed())

		managerCtx, stopManager := context.WithCancel(ctx)
		managerErrors := make(chan error, 1)
		go func() { managerErrors <- localManager.Start(managerCtx) }()
		DeferCleanup(func() {
			stopManager()
			Eventually(managerErrors, 10*time.Second).Should(Receive(BeNil()))
		})
		Expect(localManager.GetCache().WaitForCacheSync(managerCtx)).To(BeTrue())

		vn := h.virtualNetwork("vn-watch")
		key := client.ObjectKeyFromObject(vn)
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, vn)).To(Succeed())
			ready := readyOf(vn)
			g.Expect(ready).NotTo(BeNil())
			g.Expect(ready.Message).To(HavePrefix("waiting for network managers: "))
		}, 10*time.Second, 100*time.Millisecond).Should(Succeed())
		Expect(vn.Status.NetworkManagers).To(BeNil())

		// The wait requeues after networkingWaitInterval (10 s) and a failed
		// resolution is remembered for failedResolutionTTL (5 s): recording the
		// managers well within both proves the registration watch drove it.
		Expect(k8sClient.Create(ctx, testFabricRegistration(h.ns, ""))).To(Succeed())
		Expect(k8sClient.Create(ctx, testK8sRegistration(h.ns))).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, key, vn)).To(Succeed())
			g.Expect(vn.Status.NetworkManagers).To(Equal(testManagers(true)))
		}, 4*time.Second, 100*time.Millisecond).Should(Succeed())
	})
})
