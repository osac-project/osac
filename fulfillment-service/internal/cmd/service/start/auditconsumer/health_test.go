/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package auditconsumer

import (
	"net/http"
	"net/http/httptest"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestAuditConsumerSuite(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Audit Consumer Suite")
}

var _ = Describe("Consumer health", func() {
	It("reports liveness and readiness", func() {
		health := &consumerHealth{}
		handler := health.handler()

		for _, test := range []struct {
			path       string
			wantStatus int
		}{
			{path: "/healthz", wantStatus: http.StatusOK},
			{path: "/readyz", wantStatus: http.StatusServiceUnavailable},
		} {
			By("checking " + test.path + " before initialization")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
			Expect(response.Code).To(Equal(test.wantStatus))
		}

		health.ready.Store(true)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		Expect(response.Code).To(Equal(http.StatusOK))
	})
})
