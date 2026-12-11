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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/clientcmd"
)

const vastNFSService = "vast-csi-controller-nfs"
const vastTLSSecret = "vast-test-serving-cert"
const vastNFSClientLabel = "osac.openshift.io/vast-nfs-client"

// Use the gRPC client already in the pinned VAST image to reach the Service
// from inside Kind. Identity needs no VAST array or login.
const csiIdentityProbe = `
import grpc, sys
roots = sys.stdin.buffer.read()
channel = (grpc.secure_channel(sys.argv[1], grpc.ssl_channel_credentials(roots))
           if roots else grpc.insecure_channel(sys.argv[1]))
try:
    result = channel.unary_unary("/csi.v1.Identity/GetPluginInfo")(b"", timeout=3)
except grpc.RpcError as error:
    print(error.code().name, error.details())
    sys.exit(1)
if not result:
    sys.exit(2)
`

const rejectTLS12Probe = `
import socket, ssl, sys
context = ssl.create_default_context(cadata=sys.stdin.read())
context.minimum_version = context.maximum_version = ssl.TLSVersion.TLSv1_2
context.set_alpn_protocols(["h2"])
host, port = sys.argv[1].rsplit(":", 1)
with socket.create_connection((host, int(port)), timeout=3) as connection:
    try:
        with context.wrap_socket(connection, server_hostname=host):
            sys.exit("the NFS Service accepted TLS 1.2")
    except ssl.SSLError as error:
        if error.reason != "TLSV1_ALERT_PROTOCOL_VERSION":
            raise
`

func TestVASTNFSCSITransport(t *testing.T) {
	if os.Getenv("OSAC_TEST_VENDOR_CSI_TLS") != "1" {
		t.Skip("enable against a dedicated Kind cluster with the pinned VAST and HAProxy images")
	}
	kubeconfig := os.Getenv("KUBECONFIG")
	kube, kubeContext := vendorTestKindClient(t, kubeconfig)
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Minute)
	defer cancel()
	namespace, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "osac-vast-tls-test-"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if err := kube.CoreV1().Namespaces().Delete(cleanupCtx, namespace.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &namespace.UID},
		}); err != nil {
			t.Errorf("delete test namespace: %v", err)
		}
	})

	kubectl := func(ctx context.Context, input []byte, args ...string) error {
		flags := []string{"--kubeconfig", kubeconfig, "--context", kubeContext, "-n", namespace.Name}
		cmd := exec.CommandContext(ctx, "kubectl", slices.Concat(flags, args)...)
		cmd.Stdin = bytes.NewReader(input)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("kubectl %s: %w: %s", args[0], err, output)
		}
		if args[0] == "logs" || args[0] == "get" {
			t.Logf("kubectl %s: %s", args[0], output)
		}
		return nil
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		logCtx, logCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer logCancel()
		for _, args := range [][]string{
			{"get", "pods,svc,endpointslices", "-o", "wide"},
			{"logs", "deployment/" + vastNFSService, "--all-containers", "--prefix", "--tail=15"},
		} {
			if err := kubectl(logCtx, nil, args...); err != nil {
				t.Log(err)
			}
		}
	})
	manifests, err := exec.CommandContext(ctx, "helm", "template", "osac-vast-tls-test",
		"../../../osac-csi-driver/charts/csi-backends", "--namespace", namespace.Name,
		"--set-string", "namespace="+namespace.Name,
		"--set", "vast.enabled=true,vast.protocols.block.enabled=false,vast.protocols.nfs.enabled=true",
		"--set-string", "vast.protocols.nfs.tls.existingSecret="+vastTLSSecret,
		"--set-string", "vast.protocols.nfs.networkPolicy.operatorNamespace="+namespace.Name,
	).Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := kubectl(ctx, manifests, "apply", "-f", "-"); err != nil {
		t.Fatal(err)
	}
	pods := kube.CoreV1().Pods(namespace.Name)
	selector := metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=" + vastNFSService}
	if err := waitForMissingServingSecret(ctx, pods, kube.CoreV1().Events(namespace.Name), selector); err != nil {
		t.Fatal(err)
	}
	t.Log("VAST NFS pod waits for its serving Secret")

	serviceDNS := vastNFSService + "." + namespace.Name + ".svc"
	firstCA, firstCert, firstKey := newVendorFixtureCertificate(t, serviceDNS)
	secrets := kube.CoreV1().Secrets(namespace.Name)
	secret, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: vastTLSSecret},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: firstCert, corev1.TLSPrivateKeyKey: firstKey},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := kubectl(ctx, nil, "wait", "--for=condition=Available",
		"deployment/"+vastNFSService, "--timeout=120s"); err != nil {
		t.Fatal(err)
	}
	vendorPod := func() corev1.Pod {
		list, err := pods.List(ctx, selector)
		if err != nil || len(list.Items) != 1 {
			t.Fatalf("find NFS pod: %v", err)
		}
		return list.Items[0]
	}
	podIdentity := func() string {
		pod := vendorPod()
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == "haproxy" {
				return string(pod.UID) + ":" + status.ContainerID
			}
		}
		t.Fatal("HAProxy container status is missing")
		return ""
	}
	firstIdentity := podIdentity()
	probePod, err := pods.Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "csi-identity-probe",
			Labels: map[string]string{vastNFSClientLabel: "true"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:    "probe",
				Image:   vendorPod().Spec.Containers[0].Image,
				Command: []string{"/bin/sh", "-c", "sleep 480"},
			}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := kubectl(ctx, nil, "wait", "--for=condition=Ready",
		"pod/"+probePod.Name, "--timeout=120s"); err != nil {
		t.Fatal(err)
	}
	probe := func(ctx context.Context, hostPort string, roots []byte) error {
		return kubectl(ctx, roots, "exec", "-i", "pod/"+probePod.Name,
			"--", "/root/.venv/bin/python", "-c", csiIdentityProbe, hostPort)
	}
	serviceEndpoint := serviceDNS + ":50051"
	waitForTLS := func(roots []byte, timeout time.Duration) {
		t.Helper()
		var probeErr error
		err := wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
			err := probe(ctx, serviceEndpoint, roots)
			if ctx.Err() == nil {
				probeErr = err
			}
			return err == nil, nil
		})
		if err != nil {
			t.Fatalf("trusted CSI Identity through the Service: %v, last probe: %v", err, probeErr)
		}
	}
	waitForTLS(firstCA, 30*time.Second)
	t.Log("the verified Service accepts CSI Identity")
	if err := kubectl(ctx, firstCA, "exec", "-i", "pod/"+probePod.Name,
		"--", "/root/.venv/bin/python", "-c", rejectTLS12Probe, serviceEndpoint); err != nil {
		t.Fatalf("verify the NFS Service rejects TLS 1.2: %v", err)
	}
	for _, endpoint := range []string{serviceEndpoint, net.JoinHostPort(vendorPod().Status.PodIP, "50052")} {
		if err := probe(ctx, endpoint, nil); !vastNFSProbeUnreachable(err) {
			t.Fatalf("plaintext CSI to %s should fail: %v", endpoint, err)
		}
	}
	t.Log("the Service rejects plaintext CSI and the vendor listener is unreachable from the probe pod")

	verifyVASTNFSClientLabel(t, ctx, func(label string) error {
		return kubectl(ctx, nil, "label", "pod", probePod.Name, label)
	}, func(ctx context.Context) error {
		return probe(ctx, serviceEndpoint, firstCA)
	})
	waitForTLS(firstCA, 30*time.Second)
	t.Log("the NFS Service rejects the probe without the client label and accepts it after restoring the label")

	secondCA, secondCert, secondKey := newVendorFixtureCertificate(t, serviceDNS)
	secret = verifyVASTNFSInvalidRenewal(t, ctx, kube, vendorPod(), secret, secondCert, func() error {
		return probe(ctx, serviceEndpoint, firstCA)
	})
	secret.Data[corev1.TLSPrivateKeyKey] = secondKey
	if _, err := secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitForTLS(secondCA, 2*time.Minute)
	if podIdentity() != firstIdentity {
		t.Fatal("serving certificate change restarted HAProxy")
	}
	if err := probe(ctx, serviceEndpoint, firstCA); err == nil || !strings.Contains(err.Error(), "UNAVAILABLE") {
		t.Fatalf("the old CA should reject the replacement certificate: %v", err)
	}
	t.Log("the same HAProxy process serves the replacement certificate, which requires the new CA")
}

// verifyVASTNFSInvalidRenewal exercises the projected Secret and the running
// proxy before the test supplies the matching replacement key.
func verifyVASTNFSInvalidRenewal(
	t *testing.T, ctx context.Context, kube kubernetes.Interface, pod corev1.Pod,
	secret *corev1.Secret, cert []byte, probe func() error,
) *corev1.Secret {
	t.Helper()
	secret.Data[corev1.TLSCertKey] = cert
	updated, err := kube.CoreV1().Secrets(pod.Namespace).Update(ctx, secret, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pods := kube.CoreV1().Pods(pod.Namespace)
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		out, err := pods.GetLogs(pod.Name, &corev1.PodLogOptions{Container: "haproxy"}).DoRaw(ctx)
		return err == nil && bytes.Contains(out, []byte("HAProxy rejected the serving certificate update")), nil
	})
	if err != nil {
		t.Fatalf("wait for HAProxy to reject a mismatched certificate and key: %v", err)
	}
	if err := probe(); err != nil {
		t.Fatalf("failed renewal should retain the trusted certificate: %v", err)
	}
	return updated
}

func verifyVASTNFSClientLabel(t *testing.T, ctx context.Context,
	setLabel func(string) error, probe func(context.Context) error,
) {
	t.Helper()
	if err := setLabel(vastNFSClientLabel + "-"); err != nil {
		t.Fatal(err)
	}
	err := wait.PollUntilContextTimeout(ctx, time.Second, 20*time.Second, true, func(ctx context.Context) (bool, error) {
		probeErr := probe(ctx)
		return ctx.Err() == nil && vastNFSProbeUnreachable(probeErr), nil
	})
	if err != nil {
		t.Fatalf("NetworkPolicy did not block the unlabelled probe pod: %v", err)
	}
	if err := setLabel(vastNFSClientLabel + "=true"); err != nil {
		t.Fatal(err)
	}
}

func vastNFSProbeUnreachable(err error) bool {
	return err != nil &&
		(strings.Contains(err.Error(), "DEADLINE_EXCEEDED") || strings.Contains(err.Error(), "UNAVAILABLE"))
}

func vendorTestKindClient(t *testing.T, kubeconfig string) (*kubernetes.Clientset, string) {
	t.Helper()
	raw, err := clientcmd.LoadFromFile(kubeconfig)
	if err != nil {
		t.Fatalf("an explicit Kind kubeconfig is required: %v", err)
	}
	kubeContext := os.Getenv("OSAC_TEST_KIND_CONTEXT")
	if kubeContext == "" {
		kubeContext = raw.CurrentContext
	}
	if !strings.HasPrefix(kubeContext, "kind-") || raw.Contexts[kubeContext] == nil {
		t.Fatalf("the selected context %q must exist and refer to Kind", kubeContext)
	}
	cfg, err := clientcmd.NewNonInteractiveClientConfig(*raw, kubeContext,
		&clientcmd.ConfigOverrides{}, nil).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return kube, kubeContext
}

func waitForMissingServingSecret(ctx context.Context, pods coreclient.PodInterface,
	events coreclient.EventInterface, selector metav1.ListOptions,
) error {
	return wait.PollUntilContextTimeout(ctx, time.Second, 45*time.Second, true, func(ctx context.Context) (bool, error) {
		list, err := pods.List(ctx, selector)
		if err != nil || len(list.Items) != 1 {
			return false, err
		}
		pod := &list.Items[0]
		if pod.Status.Phase == corev1.PodRunning {
			return false, fmt.Errorf("NFS started without its serving Secret")
		}
		mountFailures, err := events.List(ctx, metav1.ListOptions{
			FieldSelector: fields.Set{"involvedObject.uid": string(pod.UID), "reason": "FailedMount"}.String(),
		})
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(mountFailures.Items, func(event corev1.Event) bool {
			return strings.Contains(event.Message, vastTLSSecret)
		}), nil
	})
}

func newVendorFixtureCertificate(t *testing.T, serviceDNS string) (ca, cert, key []byte) {
	t.Helper()
	now := time.Now()
	issuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		Subject: pkix.Name{CommonName: "VAST CSI integration test CA"},
		IsCA:    true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	issuerDER, err := x509.CreateCertificate(rand.Reader, issuer, issuer, &issuerKey.PublicKey, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	signingKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		Subject: pkix.Name{CommonName: serviceDNS}, BasicConstraintsValid: true,
		DNSNames: []string{serviceDNS}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, issuer, &signingKey.PublicKey, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(signingKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: issuerDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}
