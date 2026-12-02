/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	api "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

const (
	tlsFixtureService    = "nfs-tls-fixture"
	tlsTestVolume        = "nfs-tls-volume"
	tlsVendorCAConfigMap = "nfs-test-vendor-ca"
)

func TestVASTNFSCSIOperator(t *testing.T) {
	if os.Getenv("OSAC_TEST_VENDOR_CSI_TLS") != "1" {
		t.Skip("requires the operator test image and CRDs in the dedicated Kind test cluster")
	}
	image := os.Getenv("OSAC_TEST_OPERATOR_IMAGE")
	if image == "" {
		t.Fatal("set OSAC_TEST_OPERATOR_IMAGE to the candidate image loaded into Kind")
	}
	kubeconfig := os.Getenv("KUBECONFIG")
	kube, kubeContext := vendorTestKindClient(t, kubeconfig)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	ns, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "osac-vast-manager-"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := kube.CoreV1().Namespaces().Delete(cleanup, ns.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &ns.UID},
		}); err != nil {
			t.Errorf("delete fixture namespace: %v", err)
		}
	})

	kubectl := []string{"--kubeconfig", kubeconfig, "--context", kubeContext, "-n", ns.Name}
	helm := []string{"--kubeconfig", kubeconfig, "--kube-context", kubeContext, "-n", ns.Name}
	run := func(ctx context.Context, input []byte, binary string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return out, fmt.Errorf("%s %s: %w: %s", binary, args[len(kubectl)], err, out)
		}
		return out, nil
	}
	call := func(input []byte, args ...string) []byte {
		t.Helper()
		out, err := run(ctx, input, "kubectl", slices.Concat(kubectl, args)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	host := tlsFixtureService + "." + ns.Name + ".svc"
	ca := startVASTOperatorRecorder(t, ctx, kube, ns.Name, host, image, call)
	operator := ns.Name + "-osac-operator"
	repository, tag, ok := strings.Cut(image, ":")
	if !ok {
		t.Fatal("the candidate image must have a tag")
	}
	// Use the same Helm values the deployment uses. Only the upstream API and
	// CSI receiver are fixtures. The operator reads the projected CA file.
	_, err = run(ctx, nil, "helm", slices.Concat(helm, []string{
		"install", ns.Name, "../../charts/operator", "--atomic", "--timeout", "3m",
		"--set", "consoleProxy.disabled=true,networkManagers.enabled=false,global.networking.provisioningEnabled=false",
		"--set", "controllers.tenant=false,controllers.clusterOrder=false,controllers.computeInstance=false",
		"--set", "controllers.networking=false,controllers.storage=false,controllers.bareMetalInstance=false",
		"--set-string", "image.repository=" + repository + ",image.tag=" + tag + ",image.pullPolicy=Never",
		"--set-string", "fulfillment.serverAddress=" + host + ":8444,fulfillment.configMap.name=fixture-fulfillment-env",
		"--set-string", "fulfillment.tls.caBundle.configMap=fixture-fulfillment-ca",
		"--set-string", "vendorControllers.vast/nfs=" + host + ":8444",
		"--set-string", "vendorCSI.tls.caBundle.configMap=" + tlsVendorCAConfigMap,
	})...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if t.Failed() {
			logs, _ := run(cleanup, nil, "kubectl", slices.Concat(kubectl, []string{
				"logs", "deploy/" + operator, "--tail=35",
			})...)
			t.Logf("manager diagnostics:\n%s", logs)
		}
		if _, err := run(cleanup, nil, "helm", slices.Concat(helm, []string{"uninstall", ns.Name})...); err != nil {
			t.Errorf("remove fixture operator release: %v", err)
		}
	})

	volume := []byte(`apiVersion: osac.openshift.io/v1alpha1
kind: Volume
metadata:
  name: nfs-tls-volume
  annotations:
    osac.openshift.io/tenant: tls-tenant
spec:
  storageTier: tls-tier
  sizeGiB: 1
  accessMode: ReadWriteMany
`)
	uid := strings.TrimSpace(string(call(volume, "create", "-f", "-", "-o", "jsonpath={.metadata.uid}")))
	t.Cleanup(func() {
		// The CSI recorder owns no persistent volumes. Remove only this fixture
		// finalizer if a failed assertion leaves its Volume stuck during teardown.
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		name, _ := run(cleanup, nil, "kubectl", slices.Concat(kubectl, []string{
			"get", "volumes.osac.openshift.io", tlsTestVolume, "--ignore-not-found", "-o", "name",
		})...)
		if len(bytes.TrimSpace(name)) != 0 {
			patch := fmt.Sprintf(`[{"op":"test","path":"/metadata/uid","value":%q},`+
				`{"op":"add","path":"/metadata/finalizers","value":[]}]`, uid)
			_, err := run(cleanup, nil, "kubectl", slices.Concat(kubectl, []string{
				"patch", "volumes.osac.openshift.io", tlsTestVolume, "--type=json", "-p", patch,
			})...)
			if err != nil {
				t.Error(err)
			}
		}
	})
	call(nil, "patch", "volumes.osac.openshift.io", tlsTestVolume, "--subresource=status", "--type=merge",
		"-p", `{"status":{"provider":"vast","protocol":"NFS"}}`)

	waitVolume := func(check func(*api.Volume) bool) {
		t.Helper()
		var last api.VolumeStatus
		err := wait.PollUntilContextTimeout(ctx, time.Second, 150*time.Second, true, func(ctx context.Context) (bool, error) {
			out, err := run(ctx, nil, "kubectl", slices.Concat(kubectl, []string{
				"get", "volumes.osac.openshift.io", tlsTestVolume, "-o", "json",
			})...)
			if err != nil {
				return false, err
			}
			var vol api.Volume
			if err := json.Unmarshal(out, &vol); err != nil {
				return false, err
			}
			last = vol.Status
			return check(&vol), nil
		})
		if err != nil {
			t.Fatalf("waiting for Volume status: %v, phase=%s conditions=%+v", err, last.Phase, last.Conditions)
		}
	}
	volumeWaitingForTrust := func(v *api.Volume) bool {
		return slices.ContainsFunc(v.Status.Conditions, func(c metav1.Condition) bool {
			return c.Reason == "VendorControllerTrustUnavailable"
		})
	}
	checkCalls := func(creates, deletes int) {
		t.Helper()
		raw, err := kube.CoreV1().Pods(ns.Name).ProxyGet("http", tlsFixtureService, "8080", "admin/stats", nil).DoRaw(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var stats struct {
			Create int `json:"csiCreateCalls"`
			Delete int `json:"csiDeleteCalls"`
		}
		if err := json.Unmarshal(raw, &stats); err != nil {
			t.Fatal(err)
		}
		if stats.Create != creates || stats.Delete != deletes {
			t.Fatalf("CSI saw %d create and %d delete requests, want %d and %d", stats.Create, stats.Delete, creates, deletes)
		}
	}
	setTrust := func(bundle []byte) {
		t.Helper()
		cms := kube.CoreV1().ConfigMaps(ns.Name)
		config, err := cms.Get(ctx, tlsVendorCAConfigMap, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		config.Data = map[string]string{"service-ca.crt": string(bundle)}
		if _, err := cms.Update(ctx, config, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	waitVolume(volumeWaitingForTrust)
	checkCalls(0, 0)
	setTrust(ca)
	waitVolume(func(v *api.Volume) bool {
		return v.Status.Phase == api.VolumePhaseReady && v.Status.VendorVolumeID == "fixture-nfs-volume"
	})
	checkCalls(1, 0)
	t.Log("the deployed operator waited for trust and sent CreateVolume after the CA was projected")

	setTrust(nil)
	// Wait for the volume projection before requesting a delete.
	call(nil, "exec", "deploy/"+operator, "-c", "manager", "--", "/bin/sh", "-ec",
		`timeout 150 sh -c 'until ! test -s "$OSAC_VENDOR_CSI_CA_FILE"; do sleep 1; done'`)
	call(nil, "delete", "volumes.osac.openshift.io", tlsTestVolume, "--wait=false")
	waitVolume(func(v *api.Volume) bool {
		return v.Status.Phase == api.VolumePhaseDeleting && len(v.Finalizers) != 0 && volumeWaitingForTrust(v)
	})
	checkCalls(1, 0)
	setTrust(ca)
	call(nil, "wait", "--for=delete", "volumes.osac.openshift.io/"+tlsTestVolume, "--timeout=150s")
	checkCalls(1, 1)
	t.Log("the deployed operator retained the delete finalizer until trust was restored, then sent DeleteVolume")
}

func startVASTOperatorRecorder(t *testing.T, ctx context.Context, kube *kubernetes.Clientset,
	namespace, host, image string, kubectl func([]byte, ...string) []byte,
) []byte {
	t.Helper()
	ca, cert, key := newVendorFixtureCertificate(t, host)
	cms := kube.CoreV1().ConfigMaps(namespace)
	for name, data := range map[string]map[string]string{
		tlsVendorCAConfigMap:     nil,
		"fixture-fulfillment-ca": {"bundle.pem": string(ca)},
		"fixture-fulfillment-env": {
			"OSAC_FULFILLMENT_ISSUER_URL": "https://" + host + ":8443/realms/osac",
			"OSAC_FULFILLMENT_ENDPOINT":   "https://" + host + ":8444",
		},
	} {
		if _, err := cms.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: name}, Data: data,
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	secrets := kube.CoreV1().Secrets(namespace)
	for _, secret := range []*corev1.Secret{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "fixture-tls"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: cert, corev1.TLSPrivateKeyKey: key},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "fulfillment-controller-credentials"},
			StringData: map[string]string{
				"client-id":     cspFixtureClientIdentifier,
				"client-secret": cspFixtureClientCredentialValue,
			},
		},
	} {
		if _, err := secrets.Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(t.TempDir(), "fixture-server")
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", binary,
		"./test/integration/testdata/cspfixture")
	build.Dir = "../.."
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build recording CSI fixture: %v: %s", err, output)
	}
	fixture := fmt.Sprintf(nfsTLSRecorderManifest, tlsFixtureService, image, host)
	kubectl([]byte(fixture), "create", "-f", "-")
	kubectl(nil, "wait", "--for=jsonpath={.status.phase}=Running", "pod/"+tlsFixtureService, "--timeout=90s")
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	kubectl(data, "exec", "-i", "pod/"+tlsFixtureService, "--", "/bin/sh", "-ec",
		"cat > /work/server.tmp && chmod 0755 /work/server.tmp && mv /work/server.tmp /work/server")
	kubectl(nil, "wait", "--for=condition=Ready", "pod/"+tlsFixtureService, "--timeout=60s")
	return ca
}

const nfsTLSRecorderManifest = `apiVersion: v1
kind: Service
metadata:
  name: %[1]s
spec:
  selector:
    app: %[1]s
  ports:
    - {name: grpc, port: 8444}
    - {name: oidc, port: 8443}
---
apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
  labels:
    app: %[1]s
spec:
  automountServiceAccountToken: false
  containers:
    - name: fixture
      image: %[2]q
      imagePullPolicy: Never
      command: ["/bin/sh", "-ec"]
      args:
        - |
          until test -x /work/server; do sleep 1; done
          exec /work/server --nfs-csi --networking-provisioning-enabled=false \
            --issuer-url=https://%[3]s:8443/realms/osac
      readinessProbe:
        httpGet: {path: /healthz, port: 8080}
      volumeMounts:
        - {name: work, mountPath: /work}
        - {name: tls, mountPath: /tls, readOnly: true}
  volumes:
    - {name: work, emptyDir: {}}
    - {name: tls, secret: {secretName: fixture-tls}}
`
