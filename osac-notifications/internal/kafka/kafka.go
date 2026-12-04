/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package kafka

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/IBM/sarama"
	"github.com/xdg-go/scram"
)

// Config configures TLS and SASL for Kafka client connections.
type Config struct {
	TLSEnabled   bool   // Enable TLS for broker connections
	TLSCACert    string // Path to CA certificate file (empty = system CAs)
	SASLUser     string // SASL/SCRAM username
	SASLPassFile string // Path to file containing SASL password
}

// ApplyTo configures TLS and SASL on an existing sarama.Config.
func (c Config) ApplyTo(sc *sarama.Config) error {
	if c.TLSEnabled {
		if err := configureTLS(sc, c.TLSCACert); err != nil {
			return err
		}
	}
	if c.SASLUser != "" {
		if err := configureSASL(sc, c.SASLUser, c.SASLPassFile); err != nil {
			return err
		}
	}
	return nil
}

// Configure is an alias for ApplyTo.
func (c Config) Configure(sc *sarama.Config) error {
	return c.ApplyTo(sc)
}

func configureTLS(sc *sarama.Config, caCertPath string) error {
	sc.Net.TLS.Enable = true
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caCertPath != "" {
		caCert, err := os.ReadFile(caCertPath)
		if err != nil {
			return fmt.Errorf("reading Kafka CA cert %s: %w", caCertPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caCert) {
			return fmt.Errorf("failed to parse Kafka CA cert %s", caCertPath)
		}
		tlsCfg.RootCAs = pool
	}
	sc.Net.TLS.Config = tlsCfg
	return nil
}

func configureSASL(sc *sarama.Config, user, passFile string) error {
	if passFile == "" {
		return errors.New("kafka-sasl-password-file / KAFKA_SASL_PASSWORD_FILE is required when SASL username is set")
	}
	if !sc.Net.TLS.Enable {
		return errors.New("TLS must be enabled when SCRAM is enabled")
	}
	password, err := os.ReadFile(passFile)
	if err != nil {
		return fmt.Errorf("reading SASL password file %s: %w", passFile, err)
	}
	trimmed := strings.TrimSpace(string(password))
	if trimmed == "" {
		return fmt.Errorf("SASL password file %s is empty", passFile)
	}
	sc.Net.SASL.Enable = true
	sc.Net.SASL.Mechanism = sarama.SASLTypeSCRAMSHA512
	sc.Net.SASL.User = user
	sc.Net.SASL.Password = trimmed
	sc.Net.SASL.SCRAMClientGeneratorFunc = func() sarama.SCRAMClient {
		return &scramClient{}
	}
	return nil
}

// scramClient implements sarama.SCRAMClient for SCRAM-SHA-512 authentication.
type scramClient struct {
	conversation *scram.ClientConversation
}

func (c *scramClient) Begin(userName, password, authzID string) error {
	client, err := scram.SHA512.NewClient(userName, password, authzID)
	if err != nil {
		return err
	}
	c.conversation = client.NewConversation()
	return nil
}

func (c *scramClient) Step(challenge string) (string, error) {
	return c.conversation.Step(challenge)
}

func (c *scramClient) Done() bool {
	return c.conversation.Done()
}
