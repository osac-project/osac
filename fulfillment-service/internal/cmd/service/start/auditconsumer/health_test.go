/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package auditconsumer

import (
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/logging"
)

func TestAuditConsumerSuite(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Audit Consumer Suite")
}

var _ = Describe("Consumer health", func() {
	It("serves health endpoints through the command", func(ctx SpecContext) {
		healthListener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		healthAddress := healthListener.Addr().String()
		Expect(healthListener.Close()).To(Succeed())

		command := Cmd()
		Expect(command.Flags().Set("health-listener-address", healthAddress)).To(Succeed())
		Expect(command.Flags().Set("kafka-properties", "brokers=localhost:9092")).To(Succeed())
		Expect(command.Flags().Set("db-url", "postgres://localhost/fulfillment")).To(Succeed())

		// Command execution reaches dependency setup after opening its health
		// listener. A bounded request verifies the command exposes liveness.
		result := make(chan error, 1)
		go func() {
			result <- command.ExecuteContext(logging.LoggerIntoContext(ctx, slog.Default()))
		}()

		var response *http.Response
		Eventually(func() int {
			var requestErr error
			response, requestErr = http.Get("http://" + healthAddress + "/healthz")
			if requestErr != nil {
				return 0
			}
			return response.StatusCode
		}, "5s", "50ms").Should(Equal(http.StatusOK))
		defer response.Body.Close()

		select {
		case err := <-result:
			Expect(err).To(HaveOccurred())
		case <-time.After(5 * time.Second):
			Fail("command did not stop after dependency initialization failed")
		}
	})
})
