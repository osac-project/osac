/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package kafka_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/osac-notifications/internal/kafka"
)

var _ = Describe("FromEnv", func() {
	It("enables TLS by default when KAFKA_TLS_ENABLED is unset", func() {
		GinkgoT().Setenv("KAFKA_TLS_ENABLED", "")
		cfg := kafka.FromEnv()
		Expect(cfg.TLSEnabled).To(BeTrue())
	})

	It("disables TLS when KAFKA_TLS_ENABLED is 'false'", func() {
		GinkgoT().Setenv("KAFKA_TLS_ENABLED", "false")
		cfg := kafka.FromEnv()
		Expect(cfg.TLSEnabled).To(BeFalse())
	})

	It("enables TLS when KAFKA_TLS_ENABLED is 'true'", func() {
		GinkgoT().Setenv("KAFKA_TLS_ENABLED", "true")
		cfg := kafka.FromEnv()
		Expect(cfg.TLSEnabled).To(BeTrue())
	})

	It("reads CA cert and SASL configuration", func() {
		GinkgoT().Setenv("KAFKA_TLS_CA_CERT", "/etc/kafka/ca.crt")
		GinkgoT().Setenv("KAFKA_SASL_USERNAME", "notifications-user")
		GinkgoT().Setenv("KAFKA_SASL_PASSWORD_FILE", "/run/secrets/kafka-password")
		cfg := kafka.FromEnv()
		Expect(cfg.TLSCACert).To(Equal("/etc/kafka/ca.crt"))
		Expect(cfg.SASLUser).To(Equal("notifications-user"))
		Expect(cfg.SASLPassFile).To(Equal("/run/secrets/kafka-password"))
	})
})
