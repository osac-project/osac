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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	itesting "github.com/osac-project/osac/fulfillment-service/internal/testing"
)

type keycloakFixture struct {
	issuer           string
	secrets          secretStoreFixture
	certFile         string
	fullScopeAllowed bool
}

func startKeycloak(ctx context.Context, tool, source string) keycloakFixture {
	GinkgoHelper()
	root, err := filepath.Abs("../../..")
	Expect(err).ToNot(HaveOccurred())
	installer := filepath.Join(root, "osac-installer")
	chart := filepath.Join(installer, "charts/osac-infra")
	prerequisites := filepath.Join(installer, "prerequisites/keycloak/service")
	// Check complete shared parity and the exact Helm-only AAP records before substitution.
	Expect(compatibleShippedRealmArtifacts(filepath.Join(chart, "files/realm.json"),
		filepath.Join(prerequisites, "files/realm.json"))).To(Succeed())
	var values struct {
		Keycloak struct {
			Images struct {
				Keycloak string `yaml:"keycloak"`
			} `yaml:"images"`
		} `yaml:"keycloak"`
	}
	readYAML(filepath.Join(chart, "values.yaml"), &values)
	var deployment struct {
		Spec struct {
			Template struct {
				Spec struct {
					InitContainers []struct {
						Name    string   `yaml:"name"`
						Command []string `yaml:"command"`
					} `yaml:"initContainers"`
					Containers []struct {
						Name  string `yaml:"name"`
						Image string `yaml:"image"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	readYAML(filepath.Join(prerequisites, "deployment.yaml"), &deployment)

	// Ginkgo owns the private parent directory and removes it after cleanup.
	dir := GinkgoT().TempDir()
	importDir := filepath.Join(dir, "import")
	configDir := filepath.Join(dir, "config")
	binDir := filepath.Join(dir, "bin")
	for _, path := range []string{importDir, configDir, binDir} {
		Expect(os.Mkdir(path, 0755)).To(Succeed())
	}
	// The container must be able to traverse the mounted directories even under a restrictive umask.
	for _, path := range []string{importDir, configDir} {
		Expect(os.Chmod(path, 0755)).To(Succeed())
	}
	secrets := newSecretStoreFixture(binDir)
	resolved := filepath.Join(importDir, "osac-realm.json")
	raw := filepath.Join(chart, "files/realm.json")
	script := filepath.Join(chart, "files/hooks/resolve-realm-secrets.sh")
	image := values.Keycloak.Images.Keycloak
	if source == "prerequisites" {
		raw = filepath.Join(prerequisites, "files/realm.json")
		script = filepath.Join(dir, "resolve.sh")
		found := false
		for _, container := range deployment.Spec.Template.Spec.InitContainers {
			if container.Name == "resolve-realm-secrets" {
				Expect(container.Command).To(HaveLen(3))
				// The static manifest uses absolute mount paths. Redirect only
				// those paths, as in the installer's UI redirect URI test.
				body := strings.NewReplacer(
					"/realm-raw/realm.json", shellQuote(raw),
					"/realm/realm.json", shellQuote(resolved),
				).Replace(container.Command[2])
				Expect(os.WriteFile(script, []byte(body), 0600)).To(Succeed())
				found = true
			}
		}
		Expect(found).To(BeTrue(), "the prerequisite resolver must exist")
		image = ""
		for _, container := range deployment.Spec.Template.Spec.Containers {
			if container.Name == "keycloak" {
				image = container.Image
			}
		}
	}
	Expect(image).ToNot(BeEmpty())
	command := exec.CommandContext(ctx, "bash", script)
	command.Env = append(secrets.environment(),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"KEYCLOAK_NAMESPACE=keycloak",
		"REALM_ADMIN_USERNAME=realm-test-admin", "REALM_ADMIN_PASSWORD="+secrets.realmAdmin,
		"OSAC_UI_URL=https://localhost", "REALM_RAW_PATH="+raw, "REALM_OUTPUT_PATH="+resolved,
	)
	// Don't print resolver output: future resolver errors could contain credentials.
	Expect(command.Run()).To(Succeed(), "the shipped secret resolver must succeed")

	var realm struct {
		Clients []struct {
			ClientID         string `json:"clientId"`
			FullScopeAllowed *bool  `json:"fullScopeAllowed"`
		} `json:"clients"`
	}
	data, err := os.ReadFile(resolved)
	Expect(err).ToNot(HaveOccurred())
	fixture := keycloakFixture{
		secrets: secrets,
	}
	Expect(json.Unmarshal(data, &realm)).To(Succeed())
	fullScopeAllowed := true
	for _, client := range realm.Clients {
		if client.ClientID == "osac-csi-driver" && client.FullScopeAllowed != nil {
			fullScopeAllowed = *client.FullScopeAllowed
		}
	}

	cert, key, ca := itesting.LocalhostCertificateFiles()
	DeferCleanup(os.Remove, ca)
	certFile := filepath.Join(configDir, "tls.crt")
	keyFile := filepath.Join(configDir, "tls.key")
	Expect(os.Rename(cert, certFile)).To(Succeed())
	Expect(os.Rename(key, keyFile)).To(Succeed())
	// Container-readable files remain under the private test directory on the host.
	for _, path := range []string{certFile, keyFile, resolved} {
		Expect(os.Chmod(path, 0644)).To(Succeed())
	}
	name := "osac-realm-auth-" + rand.Text()
	DeferCleanup(removeKeycloakContainer, tool, name)
	args := []string{"run", "--detach", "--name", name,
		"--publish", "127.0.0.1::8443",
		"--volume", importDir + ":/opt/keycloak/data/import:ro,Z",
		"--volume", configDir + ":/test-config:ro,Z",
	}
	args = append(args,
		image, "start", "--db=dev-file", "--hostname-strict=false", "--http-enabled=false",
		"--https-certificate-file=/test-config/tls.crt", "--https-certificate-key-file=/test-config/tls.key",
		"--import-realm",
	)
	command = exec.CommandContext(ctx, tool, args...)
	if command.Run() != nil {
		Fail("Keycloak startup command failed (output withheld)")
	}
	address := runContainerCommand(ctx, tool, "port", name, "8443/tcp")
	Expect(address).To(HavePrefix("127.0.0.1:"))
	_, err = fmt.Fprintf(GinkgoWriter, "realm=%s image=%s fresh_startup_import=true\n", source, image)
	Expect(err).ToNot(HaveOccurred())
	fixture.issuer = "https://" + address + "/realms/osac"
	fixture.certFile, fixture.fullScopeAllowed = certFile, fullScopeAllowed
	return fixture
}

func removeKeycloakContainer(tool, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// A daemon can finish creating the container after the run command has exited.
	retryUntil := time.Now().Add(2 * time.Second)
	for {
		command := exec.CommandContext(ctx, tool, "rm", "--force", name)
		command.WaitDelay = time.Second
		output, err := command.Output()
		if err == nil && strings.TrimSpace(string(output)) != "" {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("remove Keycloak container: %w", ctx.Err())
		}
		// Some CLI versions exit successfully with no output when the name is absent.
		missing := err == nil
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			diagnostic := string(exitErr.Stderr)
			missing = strings.Contains(diagnostic, "No such container: "+name) ||
				strings.Contains(diagnostic, "no container with ID or name "+fmt.Sprintf("%q", name)+" found")
		}
		if !missing {
			return errors.New("failed to force-remove Keycloak container (output withheld)")
		}
		if !time.Now().Before(retryUntil) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("remove Keycloak container: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func readYAML(path string, target any) {
	GinkgoHelper()
	data, err := os.ReadFile(path)
	Expect(err).ToNot(HaveOccurred())
	Expect(yaml.Unmarshal(data, target)).To(Succeed())
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func runContainerCommand(ctx context.Context, tool string, args ...string) string {
	GinkgoHelper()
	output, err := exec.CommandContext(ctx, tool, args...).Output()
	Expect(err).ToNot(HaveOccurred(), "container command %s must succeed", args[0])
	return strings.TrimSpace(string(output))
}
