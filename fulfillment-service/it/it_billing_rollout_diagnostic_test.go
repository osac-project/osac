/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"fmt"
	"os"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
)

// DIAGNOSTIC ONLY (OSAC-8705): restarts the shared grpc-server repeatedly and measures the ingress readiness window
// after each rollout with the same gate the billing specs use, to sample the tail of the convergence time.
var _ = Describe("Billing stub rollout diagnostics", Serial, func() {
	It("measures ingress readiness after grpc-server restarts", func(ctx context.Context) {
		kube := tool.KubeClient()
		for index := range 20 {
			current := &appsv1.Deployment{}
			Expect(kube.Get(ctx, billingDeploymentKey(), current)).To(Succeed())
			if current.Spec.Template.Annotations == nil {
				current.Spec.Template.Annotations = map[string]string{}
			}
			current.Spec.Template.Annotations["osac.openshift.io/diagnostic-restart"] = uuid.New()
			Expect(kube.Update(ctx, current)).To(Succeed())
			started := time.Now()
			Expect(rolloutBillingDeployment(ctx, kube)).To(Succeed())
			fmt.Fprintf(os.Stdout, "billing-stub-restart index=%d rollout=%s\n", index,
				time.Since(started).Round(time.Millisecond))
			waitBillingAPIsReady(ctx)
		}
	}, NodeTimeout(20*time.Minute))
})
