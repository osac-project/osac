/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

// Command billing-stub serves the deterministic billing stub over TLS, so a lab or demo deployment can point the
// real M360 billing adapter at scripted wallet states without a provider, credentials or a live tenant.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingstub"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

// run parses the flags, loads the scenario file, serves it over TLS and blocks until the process is asked to stop.
func run(args []string) error {
	flags := flag.NewFlagSet("billing-stub", flag.ContinueOnError)
	listen := flags.String("listen", "0.0.0.0:8443", "address to serve the stub on")
	host := flags.String(
		"host", "localhost", "DNS name or IP address the TLS certificate names, as the client sees it")
	scenarioPath := flags.String("scenario", "", "path to a billingfake scenario JSON file")
	certPath := flags.String("cert", "", "path to a PEM server certificate to serve with; with -key, replaces the"+
		" self-signed certificate so a restart does not rotate the CA its callers trust")
	keyPath := flags.String("key", "", "path to the PEM private key of -cert")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *scenarioPath == "" {
		return fmt.Errorf("the -scenario flag is required")
	}
	if (*certPath == "") != (*keyPath == "") {
		return fmt.Errorf("-cert and -key must be given together")
	}
	data, err := os.ReadFile(*scenarioPath)
	if err != nil {
		return fmt.Errorf("failed to read the scenario file %q: %w", *scenarioPath, err)
	}
	scenario, err := billingfake.Load(data)
	if err != nil {
		return fmt.Errorf("failed to load the scenario file %q: %w", *scenarioPath, err)
	}

	stub := billingstub.New(scenario)
	if *certPath != "" {
		certPEM, err := os.ReadFile(*certPath)
		if err != nil {
			return fmt.Errorf("failed to read the certificate file %q: %w", *certPath, err)
		}
		keyPEM, err := os.ReadFile(*keyPath)
		if err != nil {
			return fmt.Errorf("failed to read the key file %q: %w", *keyPath, err)
		}
		if err := stub.StartTLSWithCert(*listen, certPEM, keyPEM); err != nil {
			return fmt.Errorf("failed to serve on %q: %w", *listen, err)
		}
	} else {
		caPEM, err := stub.StartTLS(*listen, *host)
		if err != nil {
			return fmt.Errorf("failed to serve on %q: %w", *listen, err)
		}
		// The CA is what a caller needs to trust; print it before blocking.
		fmt.Printf("billing stub CA:\n%s\n", caPEM)
	}
	defer stub.Close()

	baseURL, err := stubBaseURL(stub, *host)
	if err != nil {
		return err
	}
	fmt.Printf("billing stub listening on: %s\n", stub.URL())
	fmt.Printf("configure the billing provider with:\n")
	fmt.Printf("  OSAC_BILLING_PROVIDER=m360\n")
	fmt.Printf("  OSAC_BILLING_BASE_URL=%s\n", baseURL)
	fmt.Printf("  OSAC_BILLING_CREDENTIAL_FILE=<file holding any bearer token>\n")
	fmt.Printf("  OSAC_BILLING_CA_FILE=<file holding the CA above>\n")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	return nil
}

// stubBaseURL is the provider base URL to configure in OSAC: the certificate's host, the served port and the M360
// external API prefix the adapter appends its collection paths to.
func stubBaseURL(stub *billingstub.Stub, host string) (string, error) {
	parsed, err := url.Parse(stub.URL())
	if err != nil {
		return "", fmt.Errorf("failed to parse the served URL: %w", err)
	}
	return "https://" + net.JoinHostPort(host, parsed.Port()) + "/api/v1/external", nil
}
