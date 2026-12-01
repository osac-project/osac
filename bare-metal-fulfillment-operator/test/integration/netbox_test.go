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
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"    //nolint:revive,staticcheck
	gowiremock "github.com/wiremock/go-wiremock"
	"golang.org/x/oauth2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/oauth"
	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	bmfv1alpha1 "github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/test/netboxmock"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/test/wiremock"
	"github.com/osac-project/osac/osac-operator/test/testhelpers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	netboxDeviceListPath     = "/api/dcim/devices/"
	netboxFixture            = "bmf-netbox-fixture"
	netboxFixtureBMCUsername = "fixture-user"
	netboxTokenSecret        = "bmf-netbox-fixture-token"
)

var _ = Describe("NetBox inventory", Label("bmf-netbox"), Serial, func() {
	var (
		ns              string
		cluster         kubernetes.Interface
		deviceID        int
		selector        map[string]string
		token           string
		admin           wiremock.Admin
		fixture         *netboxmock.Fixture
		fixturePassword string
		name            string
		netboxHost      string
	)

	BeforeEach(func(ctx SpecContext) {
		ns = os.Getenv("BMF_NETBOX_IT_NAMESPACE")
		if ns == "" {
			Skip("run the installer SUITE=bmf-netbox phase")
		}
		httpsPort := os.Getenv("BMF_NETBOX_IT_HTTPS_PORT")
		if httpsPort == "" {
			httpsPort = "8443"
		}

		kubeconfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{},
		).ClientConfig()
		Expect(err).NotTo(HaveOccurred())
		cluster, err = kubernetes.NewForConfig(kubeconfig)
		Expect(err).NotTo(HaveOccurred())

		deviceID = int(time.Now().UnixMilli()%1_000_000_000 + 1)
		selector = map[string]string{"fixture": fmt.Sprintf("kind-%d", deviceID)}
		secret, err := cluster.CoreV1().Secrets(ns).Get(ctx, netboxTokenSecret, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		token = string(secret.Data["token"])
		admin = wiremock.ServiceProxyAdmin(cluster, ns, netboxFixture, "http")
		// Each spec owns this WireMock instance while it runs.
		_, err = admin(ctx, http.MethodPost, "/__admin/reset", nil)
		Expect(err).NotTo(HaveOccurred())
		fixture = configureNetBoxFixture(ctx, admin, token, deviceID, selector)
		fixturePassword = rand.Text()
		seedNetBoxBMCSecret(ctx, cluster, ns, httpsPort, deviceID, fixturePassword)

		name = fmt.Sprintf("netbox-it-%d", time.Now().UnixNano())
		netboxHost = fmt.Sprintf("netbox-%d", deviceID)
	})

	It("allocates and releases the host using the deployed Secret API", func(ctx SpecContext) {
		By("allocating and releasing a host with the installed operator")
		uid := createNetBoxBMI(ctx, cluster, ns, name, netboxHost, selector)
		verifyNetBoxAllocationAndRelease(ctx, cluster, ns, fixture, deviceID, name, uid, fixturePassword)
	})

	emptyList := gowiremock.OK().
		WithHeader("Content-Type", "application/json").
		WithJSONBody(map[string]any{"count": 0, "next": nil, "previous": nil, "results": []any{}})

	DescribeTable("allocates and releases the same BMI after NetBox recovers",
		func(ctx SpecContext, response gowiremock.Response, wantReason string, minListRequests int) {
			restoreListing := overrideNetBoxList(ctx, admin, token, selector["fixture"], response)
			uid := createNetBoxBMI(ctx, cluster, ns, name, netboxHost, selector)

			By("observing the NetBox response and the unallocated BMI")
			Eventually(ctx, func(g Gomega) {
				requests, err := fixture.RequestsFor(ctx, http.MethodGet, netboxDeviceListPath)
				g.Expect(err).NotTo(HaveOccurred())
				var matching int
				for _, request := range requests {
					if request.Query.Get("cf_fixture") == selector["fixture"] {
						matching++
					}
				}
				g.Expect(matching).To(BeNumerically(">=", minListRequests))

				object, err := testhelpers.Get(ns, "BareMetalInstance", name)
				g.Expect(err).NotTo(HaveOccurred())
				var bmi bmfv1alpha1.BareMetalInstance
				g.Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &bmi)).To(Succeed())
				g.Expect(bmi.UID).To(Equal(uid))
				g.Expect(bmi.Spec.ExternalHostID).To(BeEmpty())
				condition := bmi.GetStatusCondition(bmfv1alpha1.HostConditionAllocated)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				g.Expect(condition.Reason).To(Equal(wantReason))
				absent, err := testhelpers.Absent(ns, "BareMetalHost", netboxHost)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(absent).To(BeTrue())
			}, 2*time.Minute, 2*time.Second).Should(Succeed())

			By("restoring device listing and verifying that the same BMI allocates and releases")
			restoreListing(ctx)
			verifyNetBoxAllocationAndRelease(ctx, cluster, ns, fixture, deviceID, name, uid, fixturePassword)
		},
		Entry("after an empty device list", emptyList, bmfv1alpha1.HostConditionReasonNoMatchingHosts, 1),
		Entry("after a connection closes without a response", gowiremock.OK().WithFault(gowiremock.FaultEmptyResponse),
			bmfv1alpha1.HostConditionReasonProgressing, 2),
		Entry("after an HTTP 500 response", gowiremock.NewResponse().WithStatus(http.StatusInternalServerError),
			bmfv1alpha1.HostConditionReasonProgressing, 2),
		// An empty response delivered before the real 30s client timeout would set NoMatchingHosts.
		Entry("after the request times out", emptyList.WithFixedDelay(35*time.Second),
			bmfv1alpha1.HostConditionReasonProgressing, 2),
	)
})

func overrideNetBoxList(
	ctx SpecContext, admin wiremock.Admin, token, selector string, response gowiremock.Response,
) func(SpecContext) {
	GinkgoHelper()
	stub := gowiremock.Get(gowiremock.URLPathEqualTo(netboxDeviceListPath)).
		AtPriority(1).
		WithQueryParam("cf_fixture", gowiremock.EqualTo(selector)).
		WithHeader("Authorization", gowiremock.EqualTo("Bearer "+token)).
		WillReturnResponse(response)
	data, err := json.Marshal(stub)
	Expect(err).NotTo(HaveOccurred())
	_, err = admin(ctx, http.MethodPost, "/__admin/mappings", data)
	Expect(err).NotTo(HaveOccurred())
	stubPath := "/__admin/mappings/" + stub.UUID()
	restore := func(ctx SpecContext) {
		if stubPath == "" {
			return
		}
		_, err := admin(ctx, http.MethodDelete, stubPath, nil)
		Expect(err).NotTo(HaveOccurred())
		stubPath = ""
	}
	DeferCleanup(restore, NodeTimeout(30*time.Second))
	return restore
}

func seedNetBoxBMCSecret(
	ctx context.Context, cluster kubernetes.Interface, ns, port string, deviceID int, fixturePassword string,
) {
	bundle, err := cluster.CoreV1().ConfigMaps(ns).Get(ctx, "ca-bundle", metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	pool := x509.NewCertPool()
	Expect(pool.AppendCertsFromPEM([]byte(bundle.Data["bundle.pem"]))).To(BeTrue())

	// Use the installer's emergency administrator for fixture creation. The BMF
	// deployment retrieves the fixture with its own OAuth client.
	token, err := cluster.CoreV1().ServiceAccounts(ns).CreateToken(ctx, "admin",
		&authenticationv1.TokenRequest{}, metav1.CreateOptions{})
	Expect(err).NotTo(HaveOccurred())
	host := "fulfillment-internal-api." + ns + ".svc.cluster.local"
	conn, err := grpc.NewClient(
		"passthrough:///"+net.JoinHostPort("127.0.0.1", port),
		grpc.WithAuthority(host),
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool})),
		grpc.WithPerRPCCredentials(oauth.TokenSource{
			TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token.Status.Token}),
		}),
	)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(conn.Close)
	client := privatev1.NewSecretsClient(conn)
	name := fmt.Sprintf("netbox-bmc-it-%d", time.Now().UnixNano())
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	response, err := client.Create(callCtx, privatev1.SecretsCreateRequest_builder{
		Object: privatev1.Secret_builder{
			Metadata: privatev1.Metadata_builder{
				Name: name, Tenant: "system",
				Labels:      map[string]string{fmt.Sprintf("osac.openshift.io/netbox-device-%d", deviceID): "true"},
				Annotations: netboxFixtureAnnotations(name),
			}.Build(),
			Data: map[string][]byte{
				"username": []byte(netboxFixtureBMCUsername),
				"password": []byte(fixturePassword),
			},
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func(ctx SpecContext) {
		_, err := client.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: response.GetObject().GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
	}, NodeTimeout(30*time.Second))
}

func createNetBoxBMI(
	ctx context.Context, cluster kubernetes.Interface, ns, name, netboxHost string, selector map[string]string,
) types.UID {
	GinkgoHelper()
	netboxRuntimeSecret := netboxHost + "-bmc-secret"
	request, err := json.Marshal(bmfv1alpha1.BareMetalInstance{
		TypeMeta:   metav1.TypeMeta{APIVersion: bmfv1alpha1.GroupVersion.String(), Kind: "BareMetalInstance"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: netboxFixtureAnnotations(name)},
		Spec: bmfv1alpha1.BareMetalInstanceSpec{
			Selector:    bmfv1alpha1.HostSelectorSpec{HostSelector: selector},
			TemplateID:  "noop",
			RunStrategy: bmfv1alpha1.RunStrategyAlways,
		},
	})
	Expect(err).NotTo(HaveOccurred())
	create := exec.CommandContext(ctx, "kubectl", "create", "-n", ns, "-f", "-")
	create.Stdin = bytes.NewReader(request)
	output, err := create.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(output))
	DeferCleanup(func(ctx SpecContext) {
		err := cluster.CoreV1().Secrets(ns).Delete(ctx, netboxRuntimeSecret, metav1.DeleteOptions{})
		if !apierrors.IsNotFound(err) {
			Expect(err).NotTo(HaveOccurred())
		}
	}, NodeTimeout(30*time.Second))
	DeferCleanup(testhelpers.DeleteAndWaitForCleanup, ns, "BareMetalHost", netboxHost)
	DeferCleanup(testhelpers.DeleteAndWaitForCleanup, ns, "BareMetalInstance", name)
	instance, err := testhelpers.Get(ns, "BareMetalInstance", name)
	Expect(err).NotTo(HaveOccurred())
	return instance.GetUID()
}

func verifyNetBoxAllocationAndRelease(
	ctx context.Context, cluster kubernetes.Interface, ns string,
	fixture *netboxmock.Fixture, deviceID int, name string, uid types.UID, fixturePassword string,
) {
	GinkgoHelper()
	netboxHost := fmt.Sprintf("netbox-%d", deviceID)
	netboxRuntimeSecret := netboxHost + "-bmc-secret"

	Eventually(ctx, func(g Gomega) {
		state, err := fixture.Device(ctx, deviceID)
		g.Expect(err).NotTo(HaveOccurred())
		instance, err := testhelpers.Get(ns, "BareMetalInstance", name)
		g.Expect(err).NotTo(HaveOccurred())
		host, _, err := unstructured.NestedString(instance.Object, "spec", "externalHostID")
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(instance.GetUID()).To(Equal(uid))
		g.Expect(host).To(Equal(ns + "/" + netboxHost))
		g.Expect(state.Status).To(Equal("active"))
		g.Expect(state.CustomFields["osac_instance_id"]).To(Equal(string(instance.GetUID())))
		_, err = testhelpers.Get(ns, "BareMetalHost", netboxHost)
		g.Expect(err).NotTo(HaveOccurred())
		secret, err := cluster.CoreV1().Secrets(ns).Get(ctx, netboxRuntimeSecret, metav1.GetOptions{})
		g.Expect(err).NotTo(HaveOccurred())
		matchesFixture := string(secret.Data["username"]) == netboxFixtureBMCUsername &&
			subtle.ConstantTimeCompare(secret.Data["password"], []byte(fixturePassword)) == 1
		g.Expect(matchesFixture).To(BeTrue(), "expected the fixture BMC credentials")
	}, 2*time.Minute, 2*time.Second).Should(Succeed())

	output, err := exec.CommandContext(ctx, "kubectl", "delete", "baremetalinstance", name,
		"-n", ns, "--wait=false").CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(output))
	Eventually(ctx, func(g Gomega) {
		state, err := fixture.Device(ctx, deviceID)
		g.Expect(err).NotTo(HaveOccurred())
		instanceAbsent, err := testhelpers.Absent(ns, "BareMetalInstance", name)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(instanceAbsent).To(BeTrue())
		hostAbsent, err := testhelpers.Absent(ns, "BareMetalHost", netboxHost)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(hostAbsent).To(BeTrue())
		_, err = cluster.CoreV1().Secrets(ns).Get(ctx, netboxRuntimeSecret, metav1.GetOptions{})
		g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "expected the BMC Secret to be deleted: %v", err)
		g.Expect(state.Status).To(Equal("staged"))
		g.Expect(state.CustomFields["osac_instance_id"]).To(BeNil())
	}, 2*time.Minute, 2*time.Second).Should(Succeed())

	for _, name := range []string{netboxTokenSecret, "fulfillment-controller-credentials"} {
		_, err := cluster.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "expected %s to remain after allocation and release", name)
	}
}

func configureNetBoxFixture(
	ctx context.Context, admin wiremock.Admin, token string, deviceID int, selector map[string]string,
) *netboxmock.Fixture {
	GinkgoHelper()
	fixture, err := netboxmock.Configure(ctx, admin, []string{token}, selector, netboxmock.Device{
		ID: deviceID, Status: "staged", CustomFields: map[string]any{
			"osac_managed":     true,
			"osac_bmc_address": "redfish-virtualmedia+https://192.0.2.42/redfish/v1/Systems/1",
			"osac_boot_mac":    "aa:bb:cc:dd:ee:42",
			"fixture":          selector["fixture"],
		},
	})
	Expect(err).NotTo(HaveOccurred())
	return fixture
}

func netboxFixtureAnnotations(name string) map[string]string {
	const tenantAnnotation = "osac.openshift.io/tenant"
	const ownerReferenceAnnotation = "osac.openshift.io/owner-reference"
	return map[string]string{tenantAnnotation: "system", ownerReferenceAnnotation: name}
}
