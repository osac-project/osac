// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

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

var _ = Describe("Netris fixture admin access", func() {
	It("uses the fixture HTTPS certificate for loopback-only admin calls", func(ctx SpecContext) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()

			Expect(r.URL.Path).To(Equal("/__admin/state"))

			_, _ = w.Write([]byte(`{"ready":true}`))
		}))
		DeferCleanup(server.Close)

		certificate := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: server.TLS.Certificates[0].Certificate[0],
		})
		target, err := url.Parse(server.URL)
		Expect(err).NotTo(HaveOccurred())
		port, err := strconv.Atoi(target.Port())
		Expect(err).NotTo(HaveOccurred())

		body, err := getNetrisFixtureAdmin(ctx, port, target.Hostname(), certificate, "/__admin/state")

		Expect(err).NotTo(HaveOccurred())
		Expect(string(body)).To(Equal(`{"ready":true}`))
	})

	It("reports early kubectl port-forward failures", func(ctx SpecContext) {
		kubectl := filepath.Join(GinkgoT().TempDir(), "kubectl")
		err := os.WriteFile(kubectl, []byte("#!/bin/sh\nprintf '%s\\n' 'fixture kubectl failure' >&2\nexit 42\n"), 0o700)
		Expect(err).NotTo(HaveOccurred())

		previousPath := os.Getenv("PATH")
		Expect(os.Setenv("PATH", filepath.Dir(kubectl)+string(os.PathListSeparator)+previousPath)).To(Succeed())
		DeferCleanup(func() {
			Expect(os.Setenv("PATH", previousPath)).To(Succeed())
		})

		port, stop, err := startNetrisAdminPortForward(ctx, "osac")
		Expect(port).To(BeZero())
		Expect(stop).To(BeNil())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("exit status 42"))
		Expect(err.Error()).To(ContainSubstring("fixture kubectl failure"))
	})

	It("rejects non-HTTPS, non-loopback, and non-admin URLs", func() {
		for _, target := range []struct {
			url  string
			path string
		}{
			{url: "http://127.0.0.1:8080", path: "/__admin/state"},
			{url: "https://example.com:8080", path: "/__admin/state"},
			{url: "https://127.0.0.1:8080", path: "/api/v2/vpc"},
		} {
			_, err := localNetrisAdminURL(target.url, target.path)
			Expect(err).To(HaveOccurred(), fmt.Sprintf("%s %s must be rejected", target.url, target.path))
		}
	})
})
