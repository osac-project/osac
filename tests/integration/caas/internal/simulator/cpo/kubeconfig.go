// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cpo

import (
	"context"
	"fmt"
	"maps"
	"net"
	"strconv"

	hypershiftv1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/osac-project/osac/tests/integration/caas/internal/simulator/kube"
)

const (
	serviceNetworkKubeconfigName = "service-network-admin-kubeconfig"
	serviceNetworkKubeconfigHost = "kube-apiserver"
	serviceNetworkKubeconfigPort = int32(6443)
	kubeconfigDataKey            = "kubeconfig"
	kubeconfigScopeLabel         = "hypershift.openshift.io/kubeconfig"
)

// ensureKubeconfig publishes the observed API endpoint without guest credentials.
// Allocation waits preserve existing data; updates retain Secret identity and unrelated fields.
func (r *HostedControlPlaneReconciler) ensureKubeconfig(
	ctx context.Context,
	controlPlane *hypershiftv1.HostedControlPlane,
	service *corev1.Service,
) (*hypershiftv1.KubeconfigSecretRef, error) {
	host, port := apiEndpoint(controlPlane, service)
	if host == "" {
		return nil, nil
	}

	data, err := guestKubeconfig(controlPlane.Name, host, port, r.GuestAPICABundle)
	if err != nil {
		return nil, err
	}

	ref := hypershiftv1.KubeconfigSecretRef{Name: "admin-kubeconfig", Key: "kubeconfig"}
	if controlPlane.Spec.KubeConfig != nil {
		ref = *controlPlane.Spec.KubeConfig
		if ref.Name == "" || ref.Key == "" {
			return nil, fmt.Errorf("control-plane kubeconfig reference requires a name and key")
		}
	}

	if ref.Name == ignitionCASecretName {
		return nil, fmt.Errorf("control-plane kubeconfig conflicts with ignition CA Secret %s", ref.Name)
	}

	return &ref, r.ensureKubeconfigSecret(ctx, controlPlane, &ref, data, nil)
}

// ensureServiceNetworkKubeconfig publishes the CPO in-cluster kubeconfig used by
// the ClusterOrder controller to probe the guest API and configure ingress.
func (r *HostedControlPlaneReconciler) ensureServiceNetworkKubeconfig(
	ctx context.Context, controlPlane *hypershiftv1.HostedControlPlane,
) error {
	data, err := guestKubeconfig(controlPlane.Name, serviceNetworkKubeconfigHost,
		serviceNetworkKubeconfigPort, r.GuestAPICABundle)
	if err != nil {
		return err
	}

	ref := &hypershiftv1.KubeconfigSecretRef{Name: serviceNetworkKubeconfigName, Key: kubeconfigDataKey}

	return r.ensureKubeconfigSecret(ctx, controlPlane, ref, data,
		map[string]string{kubeconfigScopeLabel: "service"})
}

// ensureKubeconfigSecret updates only the kubeconfig and the supplied managed
// labels while preserving Secret identity and unrelated fields.
func (r *HostedControlPlaneReconciler) ensureKubeconfigSecret(
	ctx context.Context,
	controlPlane *hypershiftv1.HostedControlPlane,
	ref *hypershiftv1.KubeconfigSecretRef,
	data []byte,
	managedLabels map[string]string,
) error {
	key := client.ObjectKey{Namespace: controlPlane.Namespace, Name: ref.Name}
	secret := &corev1.Secret{}

	err := r.APIReader.Get(ctx, key, secret)
	create := apierrors.IsNotFound(err)
	if err != nil && !create {
		return err
	}

	if create {
		secret.Namespace, secret.Name = key.Namespace, key.Name
		if err := controllerutil.SetControllerReference(controlPlane, secret, r.Client.Scheme()); err != nil {
			return err
		}
	} else if !kube.MatchesController(secret, controlPlane, hypershiftv1.GroupVersion.WithKind("HostedControlPlane")) {
		return fmt.Errorf("secret %s/%s belongs to another control plane", key.Namespace, key.Name)
	}

	if secret.DeletionTimestamp != nil {
		return fmt.Errorf("control-plane kubeconfig Secret is terminating")
	}

	before := secret.DeepCopy()
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}

	secret.Data[ref.Key] = data
	if len(managedLabels) > 0 {
		if secret.Labels == nil {
			secret.Labels = make(map[string]string)
		}

		maps.Copy(secret.Labels, managedLabels)
	}

	if create {
		return r.Client.Create(ctx, secret)
	}

	if equality.Semantic.DeepEqual(before.Data, secret.Data) &&
		equality.Semantic.DeepEqual(before.Labels, secret.Labels) {
		return nil
	}

	return r.Client.Patch(ctx, secret,
		client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

// guestKubeconfig encodes the published endpoint, trusted API root and empty authentication.
func guestKubeconfig(name, host string, port int32, caBundle []byte) ([]byte, error) {
	return clientcmd.Write(clientcmdapi.Config{
		Clusters: map[string]*clientcmdapi.Cluster{
			name: {
				Server:                   "https://" + net.JoinHostPort(host, strconv.Itoa(int(port))),
				CertificateAuthorityData: caBundle,
			},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{name: {}},
		Contexts: map[string]*clientcmdapi.Context{
			name: {Cluster: name, AuthInfo: name},
		},
		CurrentContext: name,
	})
}
