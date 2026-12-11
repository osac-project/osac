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
	"os"
	"path/filepath"

	"github.com/IBM/sarama"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/osac-notifications/internal/kafka"
)

var _ = Describe("Config.ApplyTo", func() {
	It("leaves TLS and SASL off when disabled", func() {
		sc := sarama.NewConfig()
		Expect(kafka.Config{TLSEnabled: false}.ApplyTo(sc)).To(Succeed())
		Expect(sc.Net.TLS.Enable).To(BeFalse())
		Expect(sc.Net.SASL.Enable).To(BeFalse())
	})

	It("enables TLS with system roots when no CA cert is set", func() {
		sc := sarama.NewConfig()
		Expect(kafka.Config{TLSEnabled: true}.ApplyTo(sc)).To(Succeed())
		Expect(sc.Net.TLS.Enable).To(BeTrue())
		Expect(sc.Net.TLS.Config).NotTo(BeNil())
		Expect(sc.Net.TLS.Config.RootCAs).To(BeNil())
	})

	It("fails when the CA cert cannot be parsed", func() {
		certFile := filepath.Join(GinkgoT().TempDir(), "ca.crt")
		Expect(os.WriteFile(certFile, []byte("not a cert"), 0o600)).To(Succeed())
		sc := sarama.NewConfig()
		err := kafka.Config{TLSEnabled: true, TLSCACert: certFile}.ApplyTo(sc)
		Expect(err).To(MatchError(ContainSubstring("failed to parse Kafka CA cert")))
	})

	It("fails clearly when SASL user is set without a password file", func() {
		sc := sarama.NewConfig()
		err := kafka.Config{TLSEnabled: true, SASLUser: "notifications"}.ApplyTo(sc)
		Expect(err).To(MatchError(ContainSubstring("KAFKA_SASL_PASSWORD_FILE is required")))
	})

	It("fails when the SASL password file is empty", func() {
		passFile := filepath.Join(GinkgoT().TempDir(), "password")
		Expect(os.WriteFile(passFile, []byte(" \n"), 0o600)).To(Succeed())
		sc := sarama.NewConfig()
		err := kafka.Config{
			TLSEnabled:   true,
			SASLUser:     "notifications",
			SASLPassFile: passFile,
		}.ApplyTo(sc)
		Expect(err).To(MatchError(ContainSubstring("is empty")))
	})

	It("requires TLS when SASL is enabled", func() {
		passFile := filepath.Join(GinkgoT().TempDir(), "password")
		Expect(os.WriteFile(passFile, []byte("secret"), 0o600)).To(Succeed())
		sc := sarama.NewConfig()
		err := kafka.Config{
			TLSEnabled:   false,
			SASLUser:     "notifications",
			SASLPassFile: passFile,
		}.ApplyTo(sc)
		Expect(err).To(MatchError("TLS must be enabled when SCRAM is enabled"))
	})

	It("enables SCRAM-SHA-512 when user and password file are set", func() {
		passFile := filepath.Join(GinkgoT().TempDir(), "password")
		Expect(os.WriteFile(passFile, []byte("secret\n"), 0o600)).To(Succeed())
		sc := sarama.NewConfig()
		Expect(kafka.Config{
			TLSEnabled:   true,
			SASLUser:     "notifications",
			SASLPassFile: passFile,
		}.ApplyTo(sc)).To(Succeed())
		Expect(sc.Net.SASL.Enable).To(BeTrue())
		Expect(sc.Net.SASL.Mechanism).To(Equal(sarama.SASLMechanism(sarama.SASLTypeSCRAMSHA512)))
		Expect(sc.Net.SASL.User).To(Equal("notifications"))
		Expect(sc.Net.SASL.Password).To(Equal("secret"))
		Expect(sc.Net.SASL.SCRAMClientGeneratorFunc).NotTo(BeNil())
	})
})
