/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package realmauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// The only stand-in on the import path is a pre-existing Kubernetes Secret.
// Accept just the argument vectors used by the shipped resolvers, including
// Helm's namespace and versioned MCP/AAP lookups. Mutations and
// unknown lookups fail closed.
const secretStore = `#!/usr/bin/env bash
set -euo pipefail
if [[ -n "${REALM_TEST_OC_TRACE:-}" ]]; then
  call=other
  if [[ $# -eq 7 && "$1" == get && "$2" == secret && "$3" == keycloak-client-secrets &&
        "$4" == -n && "$5" == keycloak && "$6" == -o &&
        "$7" == 'jsonpath=resourceVersion={.metadata.resourceVersion} osac-mcp-exchange={.data.osac-mcp-exchange}' ]]; then
    call=mcp-versioned-read
  fi
  printf '%s\n' "$call" >> "$REALM_TEST_OC_TRACE"
fi
[[ $# -ge 3 ]] || exit 1
[[ "$1" == get && "$2" == secret && "$3" == keycloak-client-secrets ]] || exit 1
shift 3
if [[ "${1:-}" == -n ]]; then
  [[ $# -ge 2 ]] || exit 1
  [[ "$2" == keycloak ]] || exit 1
  shift 2
fi
[[ $# -ne 0 ]] || exit 0
[[ $# -eq 2 && "$1" == -o ]] || exit 1
case "$2" in
  'jsonpath={.data.osac-controller}') secret="${REALM_TEST_CONTROLLER_SECRET}" ;;
  'jsonpath={.data.osac-admin}') secret="${REALM_TEST_ADMIN_SECRET}" ;;
  'jsonpath={.data.osac-csi-driver}') secret="${REALM_TEST_CSI_SECRET}" ;;
  'jsonpath={.data.osac-ui-backend}') secret="${REALM_TEST_UI_SECRET}" ;;
  'jsonpath={.data.osac-mcp-exchange}') secret="${REALM_TEST_MCP_SECRET}" ;;
  'jsonpath={.data.osac-notifications}') secret="${REALM_TEST_NOTIFICATIONS_SECRET}" ;;
  'jsonpath=resourceVersion={.metadata.resourceVersion} osac-mcp-exchange={.data.osac-mcp-exchange}')
    printf 'resourceVersion=1 osac-mcp-exchange='
    secret="${REALM_TEST_MCP_SECRET}"
    ;;
  'jsonpath={.metadata.resourceVersion}{"|"}{.data.osac-aap-secret-reader}')
    printf '1|'
    secret="${REALM_TEST_AAP_SECRET}"
    ;;
  *) exit 1 ;;
esac
printf '%s' "$secret" | base64 | tr -d '\n'
`

type secretStoreFixture struct {
	path       string
	clients    map[string]string
	realmAdmin string
}

func newSecretStoreFixture(dir string) secretStoreFixture {
	GinkgoHelper()
	fixture := secretStoreFixture{
		path: filepath.Join(dir, "oc"),
		clients: map[string]string{
			"osac-controller":        rand.Text(),
			"osac-admin":             rand.Text(),
			"osac-csi-driver":        rand.Text(),
			"osac-ui-backend":        rand.Text(),
			"osac-mcp-exchange":      rand.Text(),
			"osac-aap-secret-reader": rand.Text(),
			"osac-notifications":     rand.Text(),
		},
		realmAdmin: rand.Text(),
	}
	Expect(os.WriteFile(fixture.path, []byte(secretStore), 0700)).To(Succeed())
	return fixture
}

func (f secretStoreFixture) environment() []string {
	return append(os.Environ(),
		"REALM_TEST_OC_TRACE=",
		"REALM_TEST_CONTROLLER_SECRET="+f.clients["osac-controller"],
		"REALM_TEST_ADMIN_SECRET="+f.clients["osac-admin"],
		"REALM_TEST_CSI_SECRET="+f.clients["osac-csi-driver"],
		"REALM_TEST_UI_SECRET="+f.clients["osac-ui-backend"],
		"REALM_TEST_MCP_SECRET="+f.clients["osac-mcp-exchange"],
		"REALM_TEST_AAP_SECRET="+f.clients["osac-aap-secret-reader"],
		"REALM_TEST_NOTIFICATIONS_SECRET="+f.clients["osac-notifications"],
	)
}

func (f secretStoreFixture) command(ctx context.Context, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, f.path, args...)
	command.Env = f.environment()
	return command
}

func (f secretStoreFixture) read(ctx context.Context, clientID string) string {
	GinkgoHelper()
	output, err := f.command(ctx, "get", "secret", "keycloak-client-secrets", "-n", "keycloak",
		"-o", "jsonpath={.data."+clientID+"}").Output()
	// Never let an assertion format command output, credentials or the environment.
	if err != nil {
		Fail("the known client-secret lookup must succeed (output withheld)")
	}
	decoded, err := base64.StdEncoding.DecodeString(string(output))
	if err != nil {
		Fail("the secret-store output must be base64 (value withheld)")
	}
	return string(decoded)
}

var _ = Describe("Realm secret-store fixture", func() {
	var fixture secretStoreFixture
	BeforeEach(func() {
		fixture = newSecretStoreFixture(GinkgoT().TempDir())
	})

	It("does not confuse the controller and CSI lookup values", func(ctx SpecContext) {
		controller := fixture.read(ctx, "osac-controller")
		csi := fixture.read(ctx, "osac-csi-driver")
		distinct := controller != csi
		Expect(distinct).To(BeTrue(), "controller and CSI lookups must return distinct secrets")
	})

	It("supports the shipped AAP reader's versioned lookup without writes", func(ctx SpecContext) {
		command := exec.CommandContext(ctx, "bash", "-c",
			`source "$1"; ensure_aap_reader_secret keycloak`, "--",
			"../../../osac-installer/charts/osac-infra/files/hooks/ensure-keycloak-client-secret.sh")
		command.Env = append(fixture.environment(),
			"PATH="+filepath.Dir(fixture.path)+string(os.PathListSeparator)+os.Getenv("PATH"))
		output, err := command.Output()
		if err != nil {
			Fail("the shipped AAP reader must use the seeded lookup without mutations (output withheld)")
		}
		value := string(output)
		Expect(value != "" && value == fixture.clients["osac-aap-secret-reader"]).To(BeTrue(), "AAP lookup must match its seed")
		distinct := value != fixture.realmAdmin
		Expect(distinct).To(BeTrue(), "AAP and administrator credentials must differ")
		for client, credential := range fixture.clients {
			if client != "osac-aap-secret-reader" {
				distinct := value != credential
				Expect(distinct).To(BeTrue(), "AAP and other client credentials must differ")
			}
		}
	})

	It("supports the shipped MCP exchange helper's versioned lookup without writes", func(ctx SpecContext) {
		trace := filepath.Join(filepath.Dir(fixture.path), "oc-calls")
		Expect(os.WriteFile(trace, nil, 0600)).To(Succeed())
		command := exec.CommandContext(ctx, "bash", "-c",
			`source "$1"; ensure_mcp_exchange_secret keycloak keycloak-client-secrets`, "--",
			"../../../osac-installer/charts/osac-infra/files/hooks/ensure-mcp-exchange-secret.sh")
		command.Env = append(fixture.environment(), "REALM_TEST_OC_TRACE="+trace,
			"PATH="+filepath.Dir(fixture.path)+string(os.PathListSeparator)+os.Getenv("PATH"))
		runErr := command.Run()
		calls, err := os.ReadFile(trace)
		Expect(err).ToNot(HaveOccurred())
		Expect(string(calls)).To(Equal("mcp-versioned-read\n"), "the shipped MCP helper must attempt exactly one versioned read")
		if runErr != nil {
			Fail("the shipped MCP helper must use the seeded lookup without mutations (output withheld)")
		}
	})

	It("keeps all client credentials separate from each other and the realm administrator", func(ctx SpecContext) {
		seen := map[string]bool{fixture.realmAdmin: true}
		for _, clientID := range []string{
			"osac-controller", "osac-admin", "osac-csi-driver", "osac-ui-backend", "osac-mcp-exchange",
		} {
			value := fixture.read(ctx, clientID)
			Expect(seen[value]).To(BeFalse(), "each client and the realm administrator need independent credentials")
			seen[value] = true
		}
	})

	DescribeTable("supports the real resolver existence probes", func(ctx SpecContext, args []string) {
		succeeded := fixture.command(ctx, args...).Run() == nil
		Expect(succeeded).To(BeTrue())
	},
		Entry("prerequisites", []string{"get", "secret", "keycloak-client-secrets"}),
		Entry("Helm", []string{"get", "secret", "keycloak-client-secrets", "-n", "keycloak"}),
	)

	DescribeTable("returns the configured value for a supported key", func(ctx SpecContext, clientID string) {
		value := fixture.read(ctx, clientID)
		Expect(value != "" && value == fixture.clients[clientID]).To(BeTrue(), "lookup must match its own seeded value")
	},
		Entry("controller", "osac-controller"),
		Entry("administrator", "osac-admin"),
		Entry("CSI", "osac-csi-driver"),
		Entry("UI backend", "osac-ui-backend"),
		Entry("MCP key checked by the Helm resolver", "osac-mcp-exchange"),
	)

	DescribeTable("rejects unsupported invocations", func(ctx SpecContext, args []string) {
		err := fixture.command(ctx, args...).Run()
		var exitErr *exec.ExitError
		rejected := errors.As(err, &exitErr) && exitErr.ExitCode() == 1
		Expect(rejected).To(BeTrue(), "unsupported secret-store invocation must fail")
	},
		Entry("unknown JSONPath key", []string{
			"get", "secret", "keycloak-client-secrets", "-o", "jsonpath={.data.unknown}",
		}),
		Entry("unknown versioned JSONPath key", []string{
			"get", "secret", "keycloak-client-secrets", "-n", "keycloak", "-o",
			`jsonpath={.metadata.resourceVersion}{"|"}{.data.unknown}`,
		}),
		Entry("unknown named versioned JSONPath key", []string{
			"get", "secret", "keycloak-client-secrets", "-n", "keycloak", "-o",
			"jsonpath=resourceVersion={.metadata.resourceVersion} unknown={.data.unknown}",
		}),
		Entry("different Secret with the same prefix", []string{
			"get", "secret", "keycloak-client-secrets-backup", "-o", "jsonpath={.data.osac-csi-driver}",
		}),
		Entry("unsupported output operation", []string{"get", "secret", "keycloak-client-secrets", "-o", "yaml"}),
		Entry("extra argument", []string{
			"get", "secret", "keycloak-client-secrets", "-o", "jsonpath={.data.osac-csi-driver}", "extra",
		}),
		Entry("different namespace", []string{
			"get", "secret", "keycloak-client-secrets", "-n", "other", "-o", "jsonpath={.data.osac-csi-driver}",
		}),
		Entry("joined arguments", []string{"get secret keycloak-client-secrets"}),
		Entry("mutation", []string{"delete", "secret", "keycloak-client-secrets"}),
		Entry("patch mutation", []string{
			"patch", "secret", "keycloak-client-secrets", "-n", "keycloak", "--type=merge", "-p", "{}",
		}),
	)
})
