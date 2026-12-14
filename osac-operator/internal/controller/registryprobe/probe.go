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

// Package registryprobe owns the guest-side registry reachability probe that
// CaaS workers run before a ClusterDeployment is handed off to CAP-Agent: it
// prepares the probe namespace, ConfigMap, pull credentials and ignition
// injection, evaluates the probe result reported by the guest, and cleans the
// transient resources up once the Worker has bound or is retired.
package registryprobe

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

const (
	ConditionType    = "RegistryAccessReady"
	namespacePrefix  = "osac-probes-"
	kubeconfigSecret = "service-network-admin-kubeconfig"
	RequestKey       = "request"
	RequestValue     = "requested"
	StatusKey        = "status"
	ImageKey         = "image"
	ReasonKey        = "reason"
	messageKey       = "message"
	WorkerLabel      = "osac.openshift.io/registry-probe-worker"
	PendingStatus    = "pending"
	// tokenLifetime bounds the guest-cluster token baked into
	// the BMI inline user data at create. Fulfillment makes that user data
	// immutable, so the token cannot be reissued when provisioning outlasts it.
	// Issuing or refreshing this credential at network handoff, and keeping it
	// out of tenant-readable user data, is tracked in OSAC-6653.
	tokenLifetime           = time.Hour
	pollInterval            = 10 * time.Second
	emptyRegistryPullSecret = `{"auths":{}}`
)

type GuestAPI struct {
	Client kubernetes.Interface
	APIURL string
	CAData []byte
}

type GuestResolver interface {
	Resolve(context.Context, *v1alpha1.ClusterOrder) (GuestAPI, error)
}

// errGuestGone means the guest control plane was authoritatively
// removed before probe cleanup completed. Cleanup callers may treat it as
// successful because guest-side probe resources no longer exist; active probe
// preparation and result reconciliation must continue to surface it.
var errGuestGone = errors.New("registry probe guest cluster is gone")

// Probe performs the guest-side registry reachability check that gates worker
// binding. It owns only the mechanics: which resources to create in the guest
// cluster, how to inject the probe into the worker ignition, and how to read
// and clean up the result. Domain reactions such as failing the worker stay
// with the caller through OnPullFailure.
type Probe struct {
	Client            client.Client
	Reader            client.Reader
	NetworkingEnabled bool
	RequeueAfter      time.Duration
	GuestResolver     GuestResolver
	OnPullFailure     func(order *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus, message string)
}

type hostedClusterResolver struct {
	management    client.Reader
	authoritative client.Reader
}

const (
	httpsScheme         = "https"
	ignitionContentsKey = "contents"
	ignitionNameKey     = "name"
)

const (
	// Resource keys owned by this package. Their values are the wire contract
	// shared with the fulfillment-service and the ClusterOrder controller.
	clusterOrderIDLabel      = "osac.openshift.io/clusterorder-uuid"
	tenantAnnotationKey      = "osac.openshift.io/tenant"
	ownerReferenceAnnotation = "osac.openshift.io/owner-reference"
)

// tenantOf returns the tenant a ClusterOrder belongs to, read from its tenant
// annotation.
func tenantOf(order *v1alpha1.ClusterOrder) string {
	return order.GetAnnotations()[tenantAnnotationKey]
}

// registryProbeManagementAPIURL returns the in-hub address used by the
// management operator to administer the HostedCluster. The worker callback
// continues to use the published APIURL: workers reach management publication
// through the tenant NAT path and the public API name. The operator itself
// must not hairpin through that public ExternalIP.
//
// The dialed port must be the one the management publication checks require the
// VIP to serve, so controlPlanePort is the HostedCluster control-plane port. An
// explicit port already carried by the stored endpoint stays authoritative, and
// 6443 is only a fallback for a HostedCluster that records no port yet.
func registryProbeManagementAPIURL(apiEndpoint string, controlPlanePort int32) (string, error) {
	endpoint := strings.TrimSpace(apiEndpoint)
	if endpoint == "" || strings.ContainsAny(endpoint, "/?#") || strings.Contains(endpoint, "://") {
		return "", fmt.Errorf("ClusterOrder APIEndpoint is not a valid management API address")
	}

	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		// Production status stores the management VIP without a port. Keep
		// accepting an IPv6 literal without a port for completeness.
		if strings.HasPrefix(endpoint, "[") || strings.HasSuffix(endpoint, "]") {
			if !strings.HasPrefix(endpoint, "[") || !strings.HasSuffix(endpoint, "]") {
				return "", fmt.Errorf("ClusterOrder APIEndpoint has an invalid host")
			}
			host = strings.TrimSuffix(strings.TrimPrefix(endpoint, "["), "]")
		} else {
			host = endpoint
		}
		if strings.Contains(endpoint, ":") && net.ParseIP(host) == nil {
			return "", fmt.Errorf("ClusterOrder APIEndpoint has an invalid port")
		}
		port = "6443"
		if controlPlanePort > 0 && controlPlanePort <= 65535 {
			port = strconv.FormatInt(int64(controlPlanePort), 10)
		}
	}
	if host == "" || port == "" {
		return "", fmt.Errorf("ClusterOrder APIEndpoint is missing host or port")
	}
	for _, digit := range port {
		if digit < '0' || digit > '9' {
			return "", fmt.Errorf("ClusterOrder APIEndpoint has an invalid port")
		}
	}
	parsedPort, err := strconv.Atoi(port)
	if err != nil || parsedPort < 1 || parsedPort > 65535 {
		return "", fmt.Errorf("ClusterOrder APIEndpoint has an invalid port")
	}
	return (&url.URL{Scheme: httpsScheme, Host: net.JoinHostPort(host, port)}).String(), nil
}

func (r hostedClusterResolver) Resolve(
	ctx context.Context, order *v1alpha1.ClusterOrder,
) (GuestAPI, error) {
	return r.resolve(ctx, order, true)
}

// ResolveForCleanup resolves the in-hub guest client without requiring the
// public callback URL, which may already have been cleared during teardown.
func (r hostedClusterResolver) ResolveForCleanup(
	ctx context.Context, order *v1alpha1.ClusterOrder,
) (GuestAPI, error) {
	return r.resolve(ctx, order, false)
}

func (r hostedClusterResolver) resolve(
	ctx context.Context, order *v1alpha1.ClusterOrder, requirePublicURL bool,
) (GuestAPI, error) {
	if r.management == nil || order == nil || order.Status.ClusterReference == nil ||
		order.Status.ClusterReference.Namespace == "" || order.Status.ClusterReference.HostedClusterName == "" {
		return GuestAPI{}, fmt.Errorf("HostedCluster reference is unavailable for registry probe")
	}
	ref := order.Status.ClusterReference
	hcpNamespace := ref.Namespace + "-" + ref.HostedClusterName
	secret := &corev1.Secret{}
	if err := r.management.Get(ctx, client.ObjectKey{Namespace: hcpNamespace, Name: kubeconfigSecret}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			gone, verifyErr := r.guestGone(ctx, ref, hcpNamespace)
			if verifyErr != nil {
				return GuestAPI{}, fmt.Errorf("verify HostedCluster registry probe guest after kubeconfig disappearance: %w", verifyErr)
			}
			if gone {
				return GuestAPI{}, errGuestGone
			}
		}
		return GuestAPI{}, fmt.Errorf("read HostedControlPlane registry probe kubeconfig: %w", err)
	}
	data := secret.Data["kubeconfig"]
	if len(data) == 0 {
		return GuestAPI{}, fmt.Errorf("HostedControlPlane registry probe kubeconfig is empty")
	}
	config, err := clientcmd.Load(data)
	if err != nil {
		return GuestAPI{}, fmt.Errorf("parse HostedControlPlane registry probe kubeconfig: %w", err)
	}
	currentContext := config.Contexts[config.CurrentContext]
	if currentContext == nil || currentContext.Cluster == "" {
		return GuestAPI{}, fmt.Errorf("HostedControlPlane registry probe kubeconfig has no current cluster")
	}
	cluster := config.Clusters[currentContext.Cluster]
	if cluster == nil || cluster.InsecureSkipTLSVerify || len(cluster.CertificateAuthorityData) == 0 {
		return GuestAPI{}, fmt.Errorf("HostedControlPlane registry probe kubeconfig has no verified certificate authority")
	}
	if requirePublicURL {
		if err := validateRegistryProbeAPIURL(order.Status.APIURL); err != nil {
			return GuestAPI{}, err
		}
	}
	publicAPIURL := strings.TrimRight(order.Status.APIURL, "/")
	controlPlanePort, err := r.managementAPIPort(ctx, ref)
	if err != nil {
		return GuestAPI{}, err
	}
	managementAPIURL, err := registryProbeManagementAPIURL(order.Status.ApiEndpoint, controlPlanePort)
	if err != nil {
		return GuestAPI{}, err
	}
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		return GuestAPI{}, fmt.Errorf("build HostedControlPlane registry probe client config: %w", err)
	}
	// The HostedControlPlane kubeconfig uses the short kube-apiserver service
	// name, which resolves only from its own namespace. The management operator
	// uses the in-hub management VIP as the network destination and retains the
	// published API hostname for TLS verification. The worker callback remains
	// publicAPIURL so the worker follows the CaaS NAT/public-name path.
	restConfig.Host = managementAPIURL
	if requirePublicURL {
		publicAPI, err := url.Parse(publicAPIURL)
		if err != nil {
			return GuestAPI{}, fmt.Errorf("parse public HostedCluster API URL: %w", err)
		}
		if publicAPI.Hostname() == "" {
			return GuestAPI{}, fmt.Errorf("public HostedCluster API URL has no hostname")
		}
		restConfig.TLSClientConfig.ServerName = publicAPI.Hostname()
	} else if restConfig.TLSClientConfig.ServerName == "" {
		// Preserve the kubeconfig certificate identity when the public callback
		// URL is gone. The transport destination is still the management VIP,
		// but TLS must use the guest API name carried by the kubeconfig.
		guestAPI, parseErr := url.Parse(cluster.Server)
		if parseErr != nil {
			return GuestAPI{}, fmt.Errorf("parse HostedControlPlane kubeconfig server URL: %w", parseErr)
		}
		if guestAPI.Hostname() == "" {
			return GuestAPI{}, fmt.Errorf("HostedControlPlane kubeconfig server URL has no hostname")
		}
		restConfig.TLSClientConfig.ServerName = guestAPI.Hostname()
	}
	restConfig.Timeout = 15 * time.Second
	guest, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return GuestAPI{}, fmt.Errorf("create HostedControlPlane registry probe client: %w", err)
	}
	return GuestAPI{
		Client: guest,
		APIURL: publicAPIURL,
		CAData: append([]byte(nil), cluster.CertificateAuthorityData...),
	}, nil
}

// guestGone confirms that a missing kubeconfig is caused by guest teardown,
// rather than a transient or partial Secret failure. The HostedCluster and its
// HostedControlPlane namespace are authoritative management-side evidence.
func (r hostedClusterResolver) guestGone(
	ctx context.Context, ref *v1alpha1.ClusterOrderClusterReferenceType, hcpNamespace string,
) (bool, error) {
	if ref == nil || ref.Namespace == "" || ref.HostedClusterName == "" {
		return false, fmt.Errorf("HostedCluster reference is unavailable")
	}
	reader := r.authoritative
	if reader == nil {
		reader = r.management
	}
	namespace := &corev1.Namespace{}
	if err := reader.Get(ctx, client.ObjectKey{Name: hcpNamespace}, namespace); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("read HostedControlPlane namespace: %w", err)
	}
	hostedCluster := &hypershiftv1beta1.HostedCluster{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.HostedClusterName}, hostedCluster); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("read HostedCluster: %w", err)
	}
	// A deletion timestamp is only a request; finalizers may still leave the
	// guest API and probe resources reachable. Wait until the HostedCluster or
	// its HostedControlPlane namespace is actually absent.
	return false, nil
}

// managementAPIPort returns the control-plane API port that the management
// publication checks require the VIP to expose. It is read from the HostedCluster
// instead of assumed, so the probe dials the port that was actually published. A
// HostedCluster without a recorded endpoint yields zero, and the URL builder then
// falls back to 6443; a missing HostedCluster is the teardown case handled by the
// kubeconfig and guest-gone path, not a port error.
func (r hostedClusterResolver) managementAPIPort(
	ctx context.Context, ref *v1alpha1.ClusterOrderClusterReferenceType,
) (int32, error) {
	reader := r.authoritative
	if reader == nil {
		reader = r.management
	}
	hostedCluster := &hypershiftv1beta1.HostedCluster{}
	err := reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.HostedClusterName}, hostedCluster)
	if apierrors.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read HostedCluster management API port: %w", err)
	}
	return hostedCluster.Status.ControlPlaneEndpoint.Port, nil
}

func validateRegistryProbeAPIURL(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != httpsScheme || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("ClusterOrder APIURL is not a safe HTTPS registry-probe callback URL")
	}
	return nil
}

func equalProbeStringSets(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	leftCopy := append([]string(nil), left...)
	rightCopy := append([]string(nil), right...)
	sort.Strings(leftCopy)
	sort.Strings(rightCopy)
	return strings.Join(leftCopy, "\x00") == strings.Join(rightCopy, "\x00")
}

type Names struct {
	namespace      string
	workerName     string
	configMap      string
	serviceAccount string
	role           string
	roleBinding    string
}

type Credentials struct {
	names         Names
	apiURL        string
	caData        []byte
	token         string
	image         string
	interfaceName string
}

func NamesFor(order *v1alpha1.ClusterOrder, workerName string, attempt int32) (Names, error) {
	if order == nil {
		return Names{}, fmt.Errorf("registry probe identity is incomplete")
	}
	clusterID := order.Labels[clusterOrderIDLabel]
	tenant := order.Annotations[tenantAnnotationKey]
	if order == nil || order.UID == "" || clusterID == "" || tenant == "" || workerName == "" || attempt < 0 {
		return Names{}, fmt.Errorf("registry probe identity is incomplete")
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", workerName, order.UID, attempt)))
	suffix := hex.EncodeToString(sum[:8])
	return Names{
		namespace:      namespaceName(clusterID),
		workerName:     workerName,
		configMap:      "worker-" + suffix,
		serviceAccount: "registry-probe-" + suffix,
		role:           "registry-probe-" + suffix,
		roleBinding:    "registry-probe-" + suffix,
	}, nil
}

func namespaceName(clusterID string) string {
	sum := sha256.Sum256([]byte(clusterID))
	return namespacePrefix + hex.EncodeToString(sum[:8])
}

// Namespace is where the guest-side probe resources for one ClusterOrder live.
func (n Names) Namespace() string { return n.namespace }

// ConfigMapName is the result ConfigMap for one worker attempt.
func (n Names) ConfigMapName() string { return n.configMap }

// Prepare creates the guest-side probe resources and returns the credentials
// injected into the worker ignition. A missing management callback URL is a
// recoverable wait, reported as a requeue rather than an error.
func (p *Probe) Prepare(
	ctx context.Context, order *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus, image, interfaceName string,
) (Credentials, ctrl.Result, error) {
	if order == nil || worker == nil || image == "" {
		return Credentials{}, ctrl.Result{}, fmt.Errorf("worker registry probe inputs are incomplete")
	}
	// The worker creation path normally gates on management publication. Keep
	// this lower-level preparation boundary fail-closed as well: status can
	// change between the due-slot check and probe preparation, and a missing
	// callback URL is a recoverable wait, not a failed worker attempt.
	if order.Spec.SupportsAutomaticCaaSEndpoints && p.NetworkingEnabled &&
		(order.Status.ClusterReference == nil || order.Status.APIURL == "" ||
			!apimeta.IsStatusConditionTrue(order.Status.Conditions,
				string(v1alpha1.ClusterOrderConditionManagementPublicationReady))) {
		return Credentials{}, ctrl.Result{RequeueAfter: p.RequeueAfter}, nil
	}
	resolver := p.GuestResolver
	if resolver == nil {
		resolver = hostedClusterResolver{management: p.Client, authoritative: p.Reader}
	}
	guest, err := resolver.Resolve(ctx, order)
	if err != nil {
		return Credentials{}, ctrl.Result{}, err
	}
	names, err := NamesFor(order, worker.Name, worker.AttemptCount)
	if err != nil {
		return Credentials{}, ctrl.Result{}, err
	}
	if err := resetConfigMap(ctx, guest.Client, order, names, image); err != nil {
		return Credentials{}, ctrl.Result{}, err
	}
	if err := ensureResources(ctx, guest.Client, order, names, image); err != nil {
		return Credentials{}, ctrl.Result{}, err
	}
	serviceAccount, err := guest.Client.CoreV1().ServiceAccounts(names.namespace).Get(
		ctx, names.serviceAccount, metav1.GetOptions{},
	)
	if err != nil {
		return Credentials{}, ctrl.Result{}, fmt.Errorf("read worker registry probe ServiceAccount: %w", err)
	}
	if serviceAccount.Annotations[tenantAnnotationKey] != tenantOf(order) ||
		serviceAccount.Annotations[ownerReferenceAnnotation] != "ClusterOrder/"+order.Name {
		return Credentials{}, ctrl.Result{}, fmt.Errorf("worker registry probe ServiceAccount ownership does not match ClusterOrder")
	}
	if serviceAccount.AutomountServiceAccountToken == nil || *serviceAccount.AutomountServiceAccountToken {
		return Credentials{}, ctrl.Result{}, fmt.Errorf("worker registry probe ServiceAccount must not automount tokens")
	}
	seconds := int64(tokenLifetime / time.Second)
	request := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &seconds}}
	token, err := guest.Client.CoreV1().ServiceAccounts(names.namespace).CreateToken(
		ctx, names.serviceAccount, request, metav1.CreateOptions{},
	)
	if err != nil {
		return Credentials{}, ctrl.Result{},
			fmt.Errorf("issue short-lived worker registry probe token: %w", err)
	}
	now := time.Now()
	if token.Status.Token == "" || !token.Status.ExpirationTimestamp.After(now) ||
		token.Status.ExpirationTimestamp.After(now.Add(tokenLifetime+time.Minute)) {
		return Credentials{}, ctrl.Result{}, fmt.Errorf("HostedCluster returned an invalid worker registry probe token")
	}
	currentAccount, err := guest.Client.CoreV1().ServiceAccounts(names.namespace).Get(ctx, names.serviceAccount, metav1.GetOptions{})
	if err != nil {
		return Credentials{}, ctrl.Result{}, fmt.Errorf("re-read worker registry probe ServiceAccount: %w", err)
	}
	if (serviceAccount.UID != "" && currentAccount.UID != serviceAccount.UID) ||
		currentAccount.Annotations[tenantAnnotationKey] != tenantOf(order) ||
		currentAccount.Annotations[ownerReferenceAnnotation] != "ClusterOrder/"+order.Name {
		return Credentials{}, ctrl.Result{}, fmt.Errorf("worker registry probe ServiceAccount changed during token request")
	}
	return Credentials{
		names: names, apiURL: guest.APIURL, caData: guest.CAData, token: token.Status.Token, image: image,
		interfaceName: interfaceName,
	}, ctrl.Result{}, nil
}

func ensureResources(
	ctx context.Context, kube kubernetes.Interface, order *v1alpha1.ClusterOrder,
	names Names, image string,
) error {
	if kube == nil || order == nil || names.namespace == "" || names.configMap == "" || image == "" {
		return fmt.Errorf("worker registry probe resource identity is incomplete")
	}
	tenant := tenantOf(order)
	clusterID := order.Labels[clusterOrderIDLabel]
	owner := "ClusterOrder/" + order.Name
	meta := objectMeta(clusterID, tenant, owner, names.workerName)
	if err := ensureNamespace(ctx, kube, names.namespace, clusterID, tenant, owner); err != nil {
		return err
	}
	if err := ensureServiceAccount(ctx, kube, names, meta, tenant, owner); err != nil {
		return err
	}
	if err := ensureRole(ctx, kube, names, meta, tenant, owner); err != nil {
		return err
	}
	if err := ensureRoleBinding(ctx, kube, names, meta, tenant, owner); err != nil {
		return err
	}
	return ensureConfigMap(ctx, kube, order, names, meta, tenant, owner, clusterID, image)
}

func objectMeta(clusterID, tenant, owner, workerName string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Labels: map[string]string{clusterOrderIDLabel: clusterID, WorkerLabel: workerName},
		Annotations: map[string]string{
			tenantAnnotationKey: tenant, ownerReferenceAnnotation: owner,
		},
	}
}

func ensureNamespace(
	ctx context.Context, kube kubernetes.Interface, namespaceName, clusterID, tenant, owner string,
) error {
	namespaceClient := kube.CoreV1().Namespaces()
	namespace, err := namespaceClient.Get(ctx, namespaceName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		namespace, err = namespaceClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   namespaceName,
			Labels: map[string]string{clusterOrderIDLabel: clusterID},
			Annotations: map[string]string{
				tenantAnnotationKey: tenant, ownerReferenceAnnotation: owner,
			},
		}}, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("ensure worker registry probe namespace: %w", err)
	}
	if namespace.Labels[clusterOrderIDLabel] != clusterID || namespace.Annotations[tenantAnnotationKey] != tenant ||
		namespace.Annotations[ownerReferenceAnnotation] != owner {
		return fmt.Errorf("worker registry probe namespace ownership does not match ClusterOrder")
	}
	return nil
}

func ensureServiceAccount(
	ctx context.Context, kube kubernetes.Interface, names Names,
	meta metav1.ObjectMeta, tenant, owner string,
) error {
	serviceAccounts := kube.CoreV1().ServiceAccounts(names.namespace)
	account, err := serviceAccounts.Get(ctx, names.serviceAccount, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		account = &corev1.ServiceAccount{ObjectMeta: *meta.DeepCopy()}
		account.Name = names.serviceAccount
		account.AutomountServiceAccountToken = ptr.To(false)
		account, err = serviceAccounts.Create(ctx, account, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("ensure worker registry probe ServiceAccount: %w", err)
	}
	if account.Annotations[tenantAnnotationKey] != tenant || account.Annotations[ownerReferenceAnnotation] != owner {
		return fmt.Errorf("worker registry probe ServiceAccount ownership does not match ClusterOrder")
	}
	if account.AutomountServiceAccountToken == nil || *account.AutomountServiceAccountToken {
		return fmt.Errorf("worker registry probe ServiceAccount must not automount tokens")
	}
	return nil
}

func ensureRole(
	ctx context.Context, kube kubernetes.Interface, names Names,
	meta metav1.ObjectMeta, tenant, owner string,
) error {
	rbac := kube.RbacV1()
	role, err := rbac.Roles(names.namespace).Get(ctx, names.role, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		role = &rbacv1.Role{ObjectMeta: *meta.DeepCopy(), Rules: []rbacv1.PolicyRule{{
			APIGroups: []string{""}, Resources: []string{"configmaps"}, ResourceNames: []string{names.configMap}, Verbs: []string{"get", "patch", "update"},
		}}}
		role.Name = names.role
		role, err = rbac.Roles(names.namespace).Create(ctx, role, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("ensure worker registry probe Role: %w", err)
	}
	if role.Annotations[tenantAnnotationKey] != tenant || role.Annotations[ownerReferenceAnnotation] != owner ||
		len(role.Rules) != 1 || !equalProbeStringSets(role.Rules[0].APIGroups, []string{""}) ||
		!equalProbeStringSets(role.Rules[0].Resources, []string{"configmaps"}) ||
		!equalProbeStringSets(role.Rules[0].Verbs, []string{"get", "patch", "update"}) ||
		!equalProbeStringSets(role.Rules[0].ResourceNames, []string{names.configMap}) {
		return fmt.Errorf("worker registry probe Role ownership or scope does not match ClusterOrder")
	}
	return nil
}

func ensureRoleBinding(
	ctx context.Context, kube kubernetes.Interface, names Names,
	meta metav1.ObjectMeta, tenant, owner string,
) error {
	rbac := kube.RbacV1()
	binding, err := rbac.RoleBindings(names.namespace).Get(ctx, names.roleBinding, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		binding = &rbacv1.RoleBinding{
			ObjectMeta: *meta.DeepCopy(),
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: names.role},
			Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: names.serviceAccount, Namespace: names.namespace}},
		}
		binding.Name = names.roleBinding
		binding, err = rbac.RoleBindings(names.namespace).Create(ctx, binding, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("ensure worker registry probe RoleBinding: %w", err)
	}
	if binding.Annotations[tenantAnnotationKey] != tenant || binding.Annotations[ownerReferenceAnnotation] != owner ||
		binding.RoleRef.APIGroup != rbacv1.GroupName || binding.RoleRef.Kind != "Role" || binding.RoleRef.Name != names.role ||
		len(binding.Subjects) != 1 || binding.Subjects[0].Kind != "ServiceAccount" ||
		binding.Subjects[0].Name != names.serviceAccount || binding.Subjects[0].Namespace != names.namespace {
		return fmt.Errorf("worker registry probe RoleBinding ownership does not match ClusterOrder")
	}
	return nil
}

func ensureConfigMap(
	ctx context.Context, kube kubernetes.Interface, order *v1alpha1.ClusterOrder,
	names Names, meta metav1.ObjectMeta, tenant, owner, clusterID, image string,
) error {
	configMaps := kube.CoreV1().ConfigMaps(names.namespace)
	cm, err := configMaps.Get(ctx, names.configMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		cm = &corev1.ConfigMap{ObjectMeta: *meta.DeepCopy(), Data: map[string]string{
			RequestKey: "false",
			StatusKey:  PendingStatus,
			ImageKey:   image,
		}}
		cm.Name = names.configMap
		cm, err = configMaps.Create(ctx, cm, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("ensure worker registry probe ConfigMap: %w", err)
	}
	if cm.Annotations[tenantAnnotationKey] != tenant || cm.Annotations[ownerReferenceAnnotation] != owner ||
		cm.Labels[clusterOrderIDLabel] != clusterID || cm.Data[ImageKey] != image {
		return fmt.Errorf("worker registry probe ConfigMap ownership or image does not match ClusterOrder")
	}
	return nil
}

func resetConfigMap(
	ctx context.Context, kube kubernetes.Interface, order *v1alpha1.ClusterOrder,
	names Names, image string,
) error {
	cm, err := kube.CoreV1().ConfigMaps(names.namespace).Get(ctx, names.configMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read worker registry probe ConfigMap for reset: %w", err)
	}
	if cm.Annotations[tenantAnnotationKey] != tenantOf(order) ||
		cm.Annotations[ownerReferenceAnnotation] != "ClusterOrder/"+order.Name ||
		cm.Labels[clusterOrderIDLabel] != order.Labels[clusterOrderIDLabel] {
		return fmt.Errorf("worker registry probe ConfigMap ownership does not match ClusterOrder")
	}
	if cm.Data[ImageKey] != image {
		if err := kube.CoreV1().ConfigMaps(names.namespace).Delete(ctx, names.configMap, deleteOptions(cm)); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale worker registry probe ConfigMap: %w", err)
		}
		return nil
	}
	if cm.Data[StatusKey] != "ready" {
		return nil
	}
	cm.Data[RequestKey] = "false"
	cm.Data[StatusKey] = PendingStatus
	delete(cm.Data, ReasonKey)
	delete(cm.Data, messageKey)
	if _, err := kube.CoreV1().ConfigMaps(names.namespace).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("reset worker registry probe ConfigMap: %w", err)
	}
	return nil
}

func probeURL(apiURL string, names Names) string {
	parsed, err := url.Parse(apiURL)
	if err != nil || parsed.Scheme != httpsScheme || parsed.Host == "" {
		return ""
	}
	parsed.Path = path.Join(parsed.Path, "api", "v1", "namespaces", names.namespace, "configmaps", names.configMap)
	parsed.RawPath = ""
	return parsed.String()
}

func InjectIgnition(ignitionRaw string, credentials Credentials, pullSecret string) (string, error) {
	if credentials.token == "" || len(credentials.caData) == 0 || credentials.apiURL == "" || credentials.image == "" {
		return "", fmt.Errorf("worker registry probe ignition inputs are incomplete")
	}
	probeURL := probeURL(credentials.apiURL, credentials.names)
	if probeURL == "" {
		return "", fmt.Errorf("worker registry probe API URL is invalid")
	}
	var ignition map[string]any
	if err := json.Unmarshal([]byte(ignitionRaw), &ignition); err != nil {
		return "", fmt.Errorf("parse discovery ignition for worker registry probe: %w", err)
	}
	if ignition == nil {
		return "", fmt.Errorf("discovery ignition must be a JSON object")
	}
	if ignition["storage"] == nil {
		ignition["storage"] = map[string]any{}
	}
	storage, ok := ignition["storage"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("discovery ignition storage section is not an object")
	}
	files := []any{}
	if rawFiles, present := storage["files"]; present {
		var ok bool
		files, ok = rawFiles.([]any)
		if !ok {
			return "", fmt.Errorf("discovery ignition storage.files must be an array")
		}
	}
	probeFiles := ignitionFiles(credentials, pullSecret, probeURL)
	for _, probeFile := range probeFiles {
		fileMap := probeFile.(map[string]any)
		filePath := fileMap["path"].(string)
		for _, existing := range files {
			existingMap, ok := existing.(map[string]any)
			if ok && existingMap["path"] == filePath {
				return "", fmt.Errorf("discovery ignition already contains OSAC registry probe file %s", filePath)
			}
		}
		files = append(files, probeFile)
	}
	storage["files"] = files
	if ignition["systemd"] == nil {
		ignition["systemd"] = map[string]any{}
	}
	systemd, ok := ignition["systemd"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("discovery ignition systemd section is not an object")
	}
	units := make([]any, 0, 2)
	if rawUnits, present := systemd["units"]; present {
		var ok bool
		units, ok = rawUnits.([]any)
		if !ok {
			return "", fmt.Errorf("discovery ignition systemd.units must be an array")
		}
	}
	for _, existing := range units {
		unitMap, ok := existing.(map[string]any)
		if ok && (unitMap[ignitionNameKey] == "osac-registry-probe.service" ||
			unitMap[ignitionNameKey] == "osac-worker-network-config.service") {
			return "", fmt.Errorf("discovery ignition already contains an OSAC worker network service")
		}
	}
	units = append(units, map[string]any{
		ignitionNameKey:     "osac-worker-network-config.service",
		"enabled":           true,
		ignitionContentsKey: workerNetworkConfigSystemdUnit,
	})
	units = append(units, map[string]any{
		ignitionNameKey:     "osac-registry-probe.service",
		"enabled":           true,
		ignitionContentsKey: registryProbeSystemdUnit,
	})
	systemd["units"] = units
	result, err := json.Marshal(ignition)
	if err != nil {
		return "", fmt.Errorf("encode worker registry probe ignition: %w", err)
	}
	return string(result), nil
}

func ignitionFiles(credentials Credentials, pullSecret, probeURL string) []any {
	type ignitionFile struct {
		path string
		mode int
		data []byte
	}
	files := make([]ignitionFile, 0, 11)
	files = append(files,
		ignitionFile{path: "/usr/local/bin/osac-worker-network-config", mode: 0755, data: []byte(workerNetworkConfigScript)},
		ignitionFile{path: "/usr/local/bin/osac-worker-registry-probe", mode: 0755, data: []byte(registryProbeScript)},
		ignitionFile{path: "/etc/osac/registry-probe/token", mode: 0600, data: []byte(credentials.token)},
		ignitionFile{path: "/etc/osac/registry-probe/ca.crt", mode: 0644, data: credentials.caData},
		ignitionFile{path: "/etc/osac/registry-probe/curl.conf", mode: 0600, data: []byte("header = \"Authorization: Bearer " + credentials.token + "\"\n")},
		ignitionFile{path: "/etc/osac/registry-probe/url", mode: 0644, data: []byte(probeURL)},
		ignitionFile{path: "/etc/osac/registry-probe/image", mode: 0644, data: []byte(credentials.image)},
		ignitionFile{path: "/etc/osac/registry-probe/auth.json", mode: 0600, data: []byte(pullSecret)},
		ignitionFile{path: "/etc/osac/registry-probe/result", mode: 0644, data: nil},
		ignitionFile{path: "/etc/osac/registry-probe/success.json", mode: 0644, data: registryProbeResultPatch(credentials.image, "ready", "ImagePulled", "Worker pulled the ClusterVersion release image")},
		ignitionFile{path: "/etc/osac/registry-probe/failure.json", mode: 0644, data: registryProbeResultPatch(credentials.image, "failed", "ImagePullFailed", "Worker could not pull the release image; inspect the osac-registry-probe.service journal on this host")},
	)
	if credentials.interfaceName != "" {
		files = append(files, ignitionFile{path: "/etc/osac/registry-probe/interface", mode: 0644, data: []byte(credentials.interfaceName)})
	}
	result := make([]any, 0, len(files))
	for _, file := range files {
		result = append(result, map[string]any{
			"path":              file.path,
			"mode":              file.mode,
			"overwrite":         true,
			"user":              map[string]any{ignitionNameKey: "root"},
			ignitionContentsKey: map[string]any{"source": "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString(file.data)},
		})
	}
	return result
}

func registryProbeResultPatch(image, status, reason, message string) []byte {
	payload, _ := json.Marshal(map[string]any{"data": map[string]string{
		StatusKey:  status,
		ReasonKey:  reason,
		messageKey: message,
		ImageKey:   image,
	}})
	return payload
}

const registryProbeSystemdUnit = `[Unit]
Description=OSAC CaaS worker registry access probe
Requires=osac-worker-network-config.service
After=network-online.target osac-worker-network-config.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/osac-worker-registry-probe
TimeoutStartSec=30min
Restart=on-failure
RestartPreventExitStatus=42
RestartSec=10s

[Install]
WantedBy=multi-user.target
`

const workerNetworkConfigSystemdUnit = `[Unit]
Description=OSAC CaaS worker tenant network configuration
Wants=NetworkManager.service
OnSuccess=osac-registry-probe.service
After=NetworkManager.service
Before=network-online.target osac-registry-probe.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/osac-worker-network-config
Restart=on-failure
RestartSec=10s
TimeoutStartSec=30min

[Install]
WantedBy=multi-user.target
`

const workerNetworkConfigScript = `#!/usr/bin/bash
set -eu

tenant_device="$(cat /etc/osac/registry-probe/interface 2>/dev/null || true)"
if [ -z "$tenant_device" ]; then
  # Provider-network-disabled workers do not carry a tenant interface
  # identity. Leave their existing route policy untouched; the registry
  # probe still exercises the worker's current path.
  exit 0
fi

connection=""
for attempt in $(seq 1 180); do
  if ! ip link show "$tenant_device" >/dev/null 2>&1; then
    sleep 1
    continue
  fi
  connection="$(nmcli -t -f UUID,DEVICE connection show --active | awk -F: -v device="$tenant_device" '$2 == device {print $1; exit}')"
  if [ -n "$connection" ]; then
    break
  fi
  sleep 1
done
if [ -z "$connection" ]; then
  # The recorded value is the fabric port name, which may be a logical port
  # like data-0 and not the Linux device name, or the tenant NIC may simply
  # not be up yet. Skip the bootstrap route policy rather than failing, so
  # osac-registry-probe.service (which Requires this unit) still runs and
  # reports on the worker's current path instead of never starting.
  echo "No active NetworkManager connection for tenant device $tenant_device; skipping bootstrap route policy"
  exit 0
fi

# The AAP worker-network MachineConfig owns MTU and full route policy. The
# bootstrap probe only selects the recorded interface and avoids changing a
# different NIC or overriding the fabric's negotiated MTU.
nmcli connection modify "$connection" ipv4.route-metric 10
nmcli connection up "$connection"
printf 'net.ipv4.ip_forward=1\n' > /etc/sysctl.d/99-osac-caas-ip-forward.conf
sysctl -w net.ipv4.ip_forward=1 >/dev/null
if ! iptables -t mangle -C PREROUTING -i "$tenant_device" -p tcp --dport 443 --tcp-flags SYN,RST SYN -j TCPMSS --set-mss 1360 2>/dev/null; then
  iptables -t mangle -I PREROUTING 1 -i "$tenant_device" -p tcp --dport 443 --tcp-flags SYN,RST SYN -j TCPMSS --set-mss 1360
fi
`

const registryProbeScript = `#!/usr/bin/bash
set -u

dir=/etc/osac/registry-probe
url=$(cat "$dir/url")
image=$(cat "$dir/image")
result_marker="$dir/result"
ca="$dir/ca.crt"
curl_config="$dir/curl.conf"
tenant_device=$(cat "$dir/interface" 2>/dev/null || true)
curl_interface=()
# The recorded fabric port name may not match a Linux device; only force the
# interface when it actually exists so curl does not fail to start.
if [ -n "$tenant_device" ] && ip link show "$tenant_device" >/dev/null 2>&1; then
  curl_interface=(--interface "$tenant_device")
fi

result_kind=$(cat "$result_marker" 2>/dev/null || true)
case "$result_kind" in
  success) result="$dir/success.json" ;;
  failure) result="$dir/failure.json" ;;
  *)
    # Leave enough time for the timeout diagnostic to run before systemd's
    # 30-minute service deadline expires. Each request may consume its full
    # curl timeout, so count elapsed time rather than fixed polling attempts.
    poll_deadline=$((SECONDS + 1740))
    while (( SECONDS < poll_deadline )); do
      response=$(curl "${curl_interface[@]}" --silent --show-error --max-time 10 --cacert "$ca" --config "$curl_config" "$url" 2>/dev/null) || response=""
      if printf '%s' "$response" | grep -Eq '"request"[[:space:]]*:[[:space:]]*"requested"'; then
        break
      fi
      sleep 5
    done

    if ! printf '%s' "${response:-}" | grep -Eq '"request"[[:space:]]*:[[:space:]]*"requested"'; then
      echo "OSAC worker registry probe request was not received before timeout"
      exit 1
    fi

    if podman pull --authfile "$dir/auth.json" "$image"; then
      result="$dir/success.json"
      result_kind=success
    else
      result="$dir/failure.json"
      result_kind=failure
    fi
    # The result is an attempt-scoped durable decision. A systemd restart
    # after a successful pull must retry only this PATCH; pulling again could
    # turn an already successful attempt into a false registry failure.
    marker_tmp="$result_marker.tmp.$$"
    if ! printf '%s\n' "$result_kind" >"$marker_tmp" || ! mv -f "$marker_tmp" "$result_marker"; then
      rm -f "$marker_tmp"
      echo "OSAC worker registry probe could not persist its result marker"
      exit 1
    fi
    ;;
esac

while true; do
  patch_status=$(curl "${curl_interface[@]}" --silent --show-error --fail-with-body --max-time 20 \
    --cacert "$ca" --config "$curl_config" --header 'Content-Type: application/merge-patch+json' \
    --request PATCH --data-binary "@$result" --output /dev/null --write-out '%{http_code}' "$url")
  patch_exit=$?
  if (( patch_exit == 0 )) && [[ "$patch_status" =~ ^2[0-9][0-9]$ ]]; then
    break
  fi
  if [[ "$patch_status" == "401" || "$patch_status" == "403" ]]; then
    echo "OSAC worker registry probe result was rejected by the controller; stopping retries"
    exit 42
  fi
  sleep 5
done
`

func resultStatus(configMap *corev1.ConfigMap) (status, reason, message, image string) {
	if configMap == nil {
		return "", "", "", ""
	}
	return configMap.Data[StatusKey], configMap.Data[ReasonKey],
		configMap.Data[messageKey], configMap.Data[ImageKey]
}

func updateWorkerRegistryProbeCondition(worker *v1alpha1.WorkerStatus, status metav1.ConditionStatus, reason, message string) {
	now := metav1.Now()
	lastTransitionTime := now
	if previous := worker.RegistryAccessReady; previous != nil && previous.Status == status {
		lastTransitionTime = previous.LastTransitionTime
	}
	worker.RegistryAccessReady = &metav1.Condition{
		Type: ConditionType, Status: status, Reason: reason,
		Message: message, ObservedGeneration: 0,
		LastTransitionTime: lastTransitionTime,
	}
}

func ConditionReady(worker *v1alpha1.WorkerStatus, image string) bool {
	return worker != nil && worker.RegistryAccessReady != nil &&
		worker.RegistryAccessReady.Type == ConditionType &&
		worker.RegistryAccessReady.Status == metav1.ConditionTrue &&
		worker.RegistryAccessReady.Message == readyMessage(image)
}

func readyMessage(image string) string {
	return fmt.Sprintf("Tenant worker image source pulled ClusterVersion release image %s", image)
}

func requestProbe(ctx context.Context, kube kubernetes.Interface, names Names,
	order *v1alpha1.ClusterOrder, image string,
) (*corev1.ConfigMap, error) {
	configMaps := kube.CoreV1().ConfigMaps(names.namespace)
	configMap, err := configMaps.Get(ctx, names.configMap, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get worker registry probe ConfigMap: %w", err)
	}
	if order == nil || configMap.Annotations[tenantAnnotationKey] != tenantOf(order) ||
		configMap.Annotations[ownerReferenceAnnotation] != "ClusterOrder/"+order.Name ||
		configMap.Labels[clusterOrderIDLabel] != order.Labels[clusterOrderIDLabel] ||
		configMap.Data[ImageKey] != image {
		return nil, fmt.Errorf("worker registry probe ConfigMap ownership or image does not match ClusterOrder")
	}
	if configMap.Data == nil {
		return nil, fmt.Errorf("worker registry probe ConfigMap has no data")
	}
	if configMap.Data[RequestKey] != RequestValue {
		configMap.Data[RequestKey] = RequestValue
		configMap, err = configMaps.Update(ctx, configMap, metav1.UpdateOptions{})
		if err != nil {
			return nil, fmt.Errorf("request worker registry probe: %w", err)
		}
	}
	return configMap, nil
}

func cleanupCredentials(
	ctx context.Context, kube kubernetes.Interface, order *v1alpha1.ClusterOrder, names Names,
) error {
	log := ctrllog.FromContext(ctx)
	var errs []error
	tenant, owner := tenantOf(order), "ClusterOrder/"+order.Name
	owned := func(object metav1.Object) bool {
		return object.GetAnnotations()[tenantAnnotationKey] == tenant &&
			object.GetAnnotations()[ownerReferenceAnnotation] == owner &&
			object.GetLabels()[clusterOrderIDLabel] == order.Labels[clusterOrderIDLabel]
	}
	// A same-name object owned by someone else must not keep this worker's
	// retirement pending. Attempt-scoped names make it unreachable for this
	// worker, so skip it and leave it in place.
	skipForeign := func(kind string, object metav1.Object) {
		log.Info("skipping foreign worker registry probe object", "kind", kind, "name", object.GetName())
	}
	roleBindings := kube.RbacV1().RoleBindings(names.namespace)
	if object, err := roleBindings.Get(ctx, names.roleBinding, metav1.GetOptions{}); err == nil {
		if !owned(object) {
			skipForeign("RoleBinding", object)
		} else if deleteErr := roleBindings.Delete(ctx, names.roleBinding, deleteOptions(object)); deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			errs = append(errs, fmt.Errorf("delete worker registry probe RoleBinding: %w", deleteErr))
		} else if err := confirmCredentialDeleted(ctx, roleBindings.Get, owned, "RoleBinding", names.roleBinding); err != nil {
			errs = append(errs, err)
		}
	} else if !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("read worker registry probe RoleBinding: %w", err))
	}
	roles := kube.RbacV1().Roles(names.namespace)
	if object, err := roles.Get(ctx, names.role, metav1.GetOptions{}); err == nil {
		if !owned(object) {
			skipForeign("Role", object)
		} else if deleteErr := roles.Delete(ctx, names.role, deleteOptions(object)); deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			errs = append(errs, fmt.Errorf("delete worker registry probe Role: %w", deleteErr))
		} else if err := confirmCredentialDeleted(ctx, roles.Get, owned, "Role", names.role); err != nil {
			errs = append(errs, err)
		}
	} else if !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("read worker registry probe Role: %w", err))
	}
	serviceAccounts := kube.CoreV1().ServiceAccounts(names.namespace)
	if object, err := serviceAccounts.Get(ctx, names.serviceAccount, metav1.GetOptions{}); err == nil {
		if !owned(object) {
			skipForeign("ServiceAccount", object)
		} else if deleteErr := serviceAccounts.Delete(ctx, names.serviceAccount, deleteOptions(object)); deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			errs = append(errs, fmt.Errorf("delete worker registry probe ServiceAccount: %w", deleteErr))
		} else if err := confirmCredentialDeleted(ctx, serviceAccounts.Get, owned, "ServiceAccount", names.serviceAccount); err != nil {
			errs = append(errs, err)
		}
	} else if !apierrors.IsNotFound(err) {
		errs = append(errs, fmt.Errorf("read worker registry probe ServiceAccount: %w", err))
	}
	return errors.Join(errs...)
}

// confirmCredentialDeleted re-reads an exact credential name after its Delete was
// accepted. Delete is asynchronous while a finalizer is present, and a credential
// that lost its worker label is invisible to the selector sweep, so an owned
// object that is still there keeps worker teardown pending.
func confirmCredentialDeleted[T metav1.Object](
	ctx context.Context,
	get func(context.Context, string, metav1.GetOptions) (T, error),
	owned func(metav1.Object) bool, kind, name string,
) error {
	remaining, err := get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("verify worker registry probe %s deletion: %w", kind, err)
	case owned(remaining):
		return fmt.Errorf("worker registry probe %s %s is still present after deletion", kind, name)
	}
	return nil
}

func deleteOptions(object metav1.Object) metav1.DeleteOptions {
	if object.GetUID() == "" {
		return metav1.DeleteOptions{}
	}
	uid := object.GetUID()
	return metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}
}

func cleanupForWorker(
	ctx context.Context, kube kubernetes.Interface, order *v1alpha1.ClusterOrder, workerName string,
) error {
	if kube == nil || order == nil || workerName == "" {
		return fmt.Errorf("worker registry probe cleanup identity is incomplete")
	}
	selector := labels.Set{
		clusterOrderIDLabel: order.Labels[clusterOrderIDLabel],
		WorkerLabel:         workerName,
	}.AsSelector().String()
	tenant := tenantOf(order)
	owner := "ClusterOrder/" + order.Name
	var errs []error
	owned := func(object metav1.Object) error {
		if object.GetLabels()[clusterOrderIDLabel] != order.Labels[clusterOrderIDLabel] ||
			object.GetAnnotations()[tenantAnnotationKey] != tenant ||
			object.GetAnnotations()[ownerReferenceAnnotation] != owner {
			return fmt.Errorf("worker registry probe object %s ownership does not match ClusterOrder", object.GetName())
		}
		return nil
	}
	// The probe Role lets a guest rewrite its own ConfigMap, so an object whose
	// ownership metadata no longer matches is not this ClusterOrder's to delete.
	// Leave it alone in the sweeps below and do not count it as pending: one
	// relabelled object must not stall worker teardown forever.
	configMaps, err := kube.CoreV1().ConfigMaps(namespaceName(order.Labels[clusterOrderIDLabel])).List(
		ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		errs = append(errs, fmt.Errorf("list worker registry probe ConfigMaps: %w", err))
	} else {
		for i := range configMaps.Items {
			object := &configMaps.Items[i]
			if owned(object) != nil {
				continue
			}
			if err := kube.CoreV1().ConfigMaps(object.Namespace).Delete(ctx, object.Name, deleteOptions(object)); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, fmt.Errorf("delete worker registry probe ConfigMap %s: %w", object.Name, err))
			}
		}
	}
	roles, err := kube.RbacV1().Roles(namespaceName(order.Labels[clusterOrderIDLabel])).List(
		ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		errs = append(errs, fmt.Errorf("list worker registry probe Roles: %w", err))
	} else {
		for i := range roles.Items {
			object := &roles.Items[i]
			if owned(object) != nil {
				continue
			}
			if err := kube.RbacV1().Roles(object.Namespace).Delete(ctx, object.Name, deleteOptions(object)); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, fmt.Errorf("delete worker registry probe Role %s: %w", object.Name, err))
			}
		}
	}
	bindings, err := kube.RbacV1().RoleBindings(namespaceName(order.Labels[clusterOrderIDLabel])).List(
		ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		errs = append(errs, fmt.Errorf("list worker registry probe RoleBindings: %w", err))
	} else {
		for i := range bindings.Items {
			object := &bindings.Items[i]
			if owned(object) != nil {
				continue
			}
			if err := kube.RbacV1().RoleBindings(object.Namespace).Delete(ctx, object.Name, deleteOptions(object)); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, fmt.Errorf("delete worker registry probe RoleBinding %s: %w", object.Name, err))
			}
		}
	}
	accounts, err := kube.CoreV1().ServiceAccounts(namespaceName(order.Labels[clusterOrderIDLabel])).List(
		ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		errs = append(errs, fmt.Errorf("list worker registry probe ServiceAccounts: %w", err))
	} else {
		for i := range accounts.Items {
			object := &accounts.Items[i]
			if owned(object) != nil {
				continue
			}
			if err := kube.CoreV1().ServiceAccounts(object.Namespace).Delete(ctx, object.Name, deleteOptions(object)); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, fmt.Errorf("delete worker registry probe ServiceAccount %s: %w", object.Name, err))
			}
		}
	}
	// Delete is asynchronous when a finalizer is present. Confirm that every
	// owned probe object has disappeared before allowing worker teardown to
	// advance; an authoritative guest-gone result remains the fast path in the
	// caller.
	errs = append(errs, verifyCleanup(ctx, kube, order, selector, owned)...)
	return errors.Join(errs...)
}

// CleanupFailedWorker removes guest-side probe resources for a worker being
// retired. The attempt clock is written before probe preparation, so cleanup
// must run even when preparation failed before RegistryProbePrepared could be
// persisted. Attempt-scoped names and ownership checks keep a same-name object
// of another ClusterOrder out of scope.
func (p *Probe) CleanupFailedWorker(
	ctx context.Context, order *v1alpha1.ClusterOrder, worker v1alpha1.WorkerStatus,
) error {
	names, err := NamesFor(order, worker.Name, worker.AttemptCount)
	if err != nil {
		return err
	}
	resolver := p.GuestResolver
	if resolver == nil {
		resolver = hostedClusterResolver{management: p.Client, authoritative: p.Reader}
	}
	guestResolver := resolver.Resolve
	if cleanupResolver, ok := resolver.(interface {
		ResolveForCleanup(context.Context, *v1alpha1.ClusterOrder) (GuestAPI, error)
	}); ok {
		guestResolver = cleanupResolver.ResolveForCleanup
	}
	guest, err := guestResolver(ctx, order)
	if err != nil {
		if errors.Is(err, errGuestGone) {
			// The guest control plane and its API have already disappeared, so
			// guest-side probe resources are gone with them. Do not block BMI,
			// Agent, or ClusterOrder teardown on an API that no longer exists.
			return nil
		}
		return fmt.Errorf("resolve guest API: %w", err)
	}
	var errs []error
	configMaps := guest.Client.CoreV1().ConfigMaps(names.namespace)
	exactOwned := func(object metav1.Object) bool {
		return object.GetAnnotations()[tenantAnnotationKey] == tenantOf(order) &&
			object.GetAnnotations()[ownerReferenceAnnotation] == "ClusterOrder/"+order.Name &&
			object.GetLabels()[clusterOrderIDLabel] == order.Labels[clusterOrderIDLabel]
	}
	requestedDeletion := false
	if configMap, readErr := configMaps.Get(ctx, names.configMap, metav1.GetOptions{}); readErr == nil {
		if !exactOwned(configMap) {
			// A same-name object owned by another ClusterOrder is outside this
			// cleanup scope. Attempt-scoped names prevent it from being reused by
			// this worker, so do not delete it or block teardown on it.
			ctrllog.FromContext(ctx).Info("skipping foreign worker registry probe ConfigMap",
				"configMap", names.configMap)
		} else if deleteErr := configMaps.Delete(ctx, names.configMap, deleteOptions(configMap)); deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			errs = append(errs, fmt.Errorf("delete worker registry probe ConfigMap: %w", deleteErr))
		} else {
			requestedDeletion = deleteErr == nil
		}
	} else if !apierrors.IsNotFound(readErr) {
		errs = append(errs, fmt.Errorf("read worker registry probe ConfigMap: %w", readErr))
	}
	if requestedDeletion {
		// Delete is asynchronous when a finalizer is present. The selector sweep
		// below cannot see a ConfigMap that lost its worker label, so confirm the
		// exact name is gone before allowing teardown to advance.
		if remaining, err := configMaps.Get(ctx, names.configMap, metav1.GetOptions{}); err == nil {
			if exactOwned(remaining) {
				errs = append(errs, fmt.Errorf("worker registry probe ConfigMap %s is still present after deletion", names.configMap))
			}
		} else if !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("verify worker registry probe ConfigMap deletion: %w", err))
		}
	}
	if err := cleanupCredentials(ctx, guest.Client, order, names); err != nil {
		errs = append(errs, err)
	}
	if err := cleanupForWorker(ctx, guest.Client, order, worker.Name); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// verifyCleanup reports one error per probe kind whose owned
// objects have not disappeared yet. Foreign objects are ignored: the delete
// sweeps leave them alone, so they must not keep this worker's teardown pending.
func verifyCleanup(
	ctx context.Context, kube kubernetes.Interface, order *v1alpha1.ClusterOrder,
	selector string, owned func(metav1.Object) error,
) []error {
	var errs []error
	verifyRemaining := func(kind string, list func() ([]metav1.Object, error)) {
		objects, err := list()
		if err != nil {
			errs = append(errs, fmt.Errorf("verify worker registry probe %s cleanup: %w", kind, err))
			return
		}
		for _, object := range objects {
			if owned(object) == nil {
				errs = append(errs, fmt.Errorf("worker registry probe %s cleanup is still pending", kind))
				return
			}
		}
	}
	verifyRemaining("ConfigMap", func() ([]metav1.Object, error) {
		items, err := kube.CoreV1().ConfigMaps(namespaceName(order.Labels[clusterOrderIDLabel])).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, err
		}
		return objectReferences(items.Items), nil
	})
	verifyRemaining("Role", func() ([]metav1.Object, error) {
		items, err := kube.RbacV1().Roles(namespaceName(order.Labels[clusterOrderIDLabel])).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, err
		}
		return objectReferences(items.Items), nil
	})
	verifyRemaining("RoleBinding", func() ([]metav1.Object, error) {
		items, err := kube.RbacV1().RoleBindings(namespaceName(order.Labels[clusterOrderIDLabel])).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, err
		}
		return objectReferences(items.Items), nil
	})
	verifyRemaining("ServiceAccount", func() ([]metav1.Object, error) {
		items, err := kube.CoreV1().ServiceAccounts(namespaceName(order.Labels[clusterOrderIDLabel])).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, err
		}
		return objectReferences(items.Items), nil
	})
	return errs
}

// objectReferences exposes typed list items as metadata objects so the
// ownership rule reads the same way for every probe kind.
func objectReferences[T any, PT interface {
	*T
	metav1.Object
}](items []T) []metav1.Object {
	references := make([]metav1.Object, 0, len(items))
	for i := range items {
		references = append(references, PT(&items[i]))
	}
	return references
}

// ReconcileResult reads the probe result and updates the worker condition. A
// failed pull is reported through OnPullFailure so the caller keeps ownership of
// the worker phase, failure telemetry and events.
func (p *Probe) ReconcileResult(
	ctx context.Context, order *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus, image string,
) (bool, error) {
	names, err := NamesFor(order, worker.Name, worker.AttemptCount)
	if err != nil {
		return false, err
	}
	resolver := p.GuestResolver
	if resolver == nil {
		resolver = hostedClusterResolver{management: p.Client, authoritative: p.Reader}
	}
	guest, err := resolver.Resolve(ctx, order)
	if err != nil {
		return false, fmt.Errorf("resolve worker registry probe API: %w", err)
	}
	configMap, err := requestProbe(ctx, guest.Client, names, order, image)
	if err != nil {
		return false, err
	}
	status, reason, _, resultImage := resultStatus(configMap)
	if resultImage != image {
		return false, fmt.Errorf("worker registry probe result image does not match the ClusterVersion release image")
	}
	switch status {
	case "ready":
		readyMessage := readyMessage(image)
		wasReady := ConditionReady(worker, image)
		updateWorkerRegistryProbeCondition(worker, metav1.ConditionTrue, "ImagePulled", readyMessage)
		if err := cleanupCredentials(ctx, guest.Client, order, names); err != nil {
			return false, err
		}
		return wasReady, nil
	case "failed":
		if reason != "ImagePullFailed" {
			reason = "ImagePullFailed"
		}
		fullMessage := fmt.Sprintf("Tenant worker image source could not pull %s; inspect the osac-registry-probe.service journal on the worker",
			image)
		updateWorkerRegistryProbeCondition(worker, metav1.ConditionFalse, reason, fullMessage)
		if p.OnPullFailure != nil {
			p.OnPullFailure(order, worker, fullMessage)
		}
		if err := cleanupCredentials(ctx, guest.Client, order, names); err != nil {
			return false, err
		}
		return false, nil
	default:
		updateWorkerRegistryProbeCondition(worker, metav1.ConditionFalse, "ProbePending",
			fmt.Sprintf("Tenant worker image source is waiting to pull %s", image))
		return false, nil
	}
}

func Image(order *v1alpha1.ClusterOrder, worker *v1alpha1.WorkerStatus) string {
	if order == nil || worker == nil {
		return ""
	}
	if worker.RegistryProbeImage != "" {
		return worker.RegistryProbeImage
	}
	for _, request := range order.Spec.NodeRequests {
		if request.NodeSet == worker.NodeSet && request.ReleaseImage != "" {
			return request.ReleaseImage
		}
	}
	return order.Spec.ReleaseImage
}

func PullSecret(order *v1alpha1.ClusterOrder) (string, error) {
	if order.Spec.PullSecret != "" {
		return order.Spec.PullSecret, nil
	}
	parameters := map[string]any{}
	if order.Spec.TemplateParameters == "" {
		return emptyRegistryPullSecret, nil
	}
	if err := json.Unmarshal([]byte(order.Spec.TemplateParameters), &parameters); err != nil {
		return "", fmt.Errorf("invalid templateParameters JSON")
	}
	if raw, exists := parameters["pull_secret"]; exists {
		pullSecret, ok := raw.(string)
		if !ok {
			return "", fmt.Errorf("templateParameters.pull_secret must be a string")
		}
		if pullSecret == "" {
			return emptyRegistryPullSecret, nil
		}
		return pullSecret, nil
	}
	return emptyRegistryPullSecret, nil
}
