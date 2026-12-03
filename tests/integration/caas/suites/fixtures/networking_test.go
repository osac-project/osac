// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("BMaaS operator availability", func() {
	It("finds the BMF operator by its chart alias label", func() {
		replicas := int32(1)
		deployment := appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name: "bmf-operator-controller-manager",
				Labels: map[string]string{
					"app.kubernetes.io/name": "bmf",
				},
			},
			Spec:   appsv1.DeploymentSpec{Replicas: &replicas},
			Status: appsv1.DeploymentStatus{AvailableReplicas: 1},
		}

		Expect(bmaasDeploymentAvailable([]appsv1.Deployment{deployment})).To(BeTrue())
	})
})
