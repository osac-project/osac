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

package controller

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
	"github.com/osac-project/osac/osac-operator/helpers"
	"github.com/osac-project/osac/osac-operator/pkg/networkmanager"
)

// Environment variables of the manager settings, rendered by the operator
// chart from global.networking.
const (
	envProvisioningEnabled         = "OSAC_PROVISIONING_ENABLED"
	envNetworkingFabricManager     = "OSAC_NETWORKING_FABRIC_MANAGER"
	envNetworkingK8sManager        = "OSAC_NETWORKING_K8S_MANAGER"
	envNetworkingSecondaryK8s      = "OSAC_NETWORKING_SECONDARY_K8S_MANAGER"
	envNetworkingEastWestEthernet  = "OSAC_NETWORKING_EAST_WEST_ETHERNET"
	envNetworkingSecurityGroupICMP = "OSAC_NETWORKING_SECURITY_GROUP_ICMP"
	envNetworkingDefaultRulesICMP  = "OSAC_NETWORKING_DEFAULT_RULES_ICMP"
)

// errDefaultRulesICMP fails a resolution whose managers cannot apply the
// default SecurityGroup rules.
var errDefaultRulesICMP = errors.New("default SecurityGroup rules use protocol icmp but not every " +
	"network manager declares security_group_icmp; use protocol all")

// ManagerSettings are the installation's network manager settings.
type ManagerSettings struct {
	// ProvisioningEnabled is false when no networking job runs; no manager is
	// resolved then.
	ProvisioningEnabled bool
	// FabricManager and K8sManager are the registration names. K8sManager may be
	// empty; FabricManager is empty only in a standalone (Kubernetes-only) installation.
	FabricManager, K8sManager string
	// SecondaryK8sManager is the registration name of the Kubernetes Manager of
	// secondary-role VirtualNetworks; may be empty. No Helm value sets it yet (OSAC-9067).
	SecondaryK8sManager string
	// EastWestEthernet enables FabricDomains; the Fabric Manager must declare eastWestEthernet.
	EastWestEthernet bool
	// SecurityGroupICMP is true when fulfillment accepts SecurityGroup rules that use protocol icmp.
	SecurityGroupICMP bool
	// DefaultRulesICMP is true when a default SecurityGroup rule uses protocol icmp.
	DefaultRulesICMP bool
}

// ManagerSettingsFromEnv reads the manager settings from the environment.
func ManagerSettingsFromEnv() ManagerSettings {
	return ManagerSettings{
		ProvisioningEnabled: helpers.GetEnvWithDefault(envProvisioningEnabled, true),
		FabricManager:       helpers.GetEnvWithDefault(envNetworkingFabricManager, ""),
		K8sManager:          helpers.GetEnvWithDefault(envNetworkingK8sManager, ""),
		SecondaryK8sManager: helpers.GetEnvWithDefault(envNetworkingSecondaryK8s, ""),
		EastWestEthernet:    helpers.GetEnvWithDefault(envNetworkingEastWestEthernet, false),
		SecurityGroupICMP:   helpers.GetEnvWithDefault(envNetworkingSecurityGroupICMP, false),
		DefaultRulesICMP:    helpers.GetEnvWithDefault(envNetworkingDefaultRulesICMP, false),
	}
}

// failedResolutionTTL is how long a failed resolution is remembered. The
// reader is uncached, so without it every reconcile of a resource that waits
// for its managers would read the registrations from the API server; a
// registration event forgets the failure at once.
const failedResolutionTTL = 5 * time.Second

// ManagerResolver resolves the configured managers from their registration
// ConfigMaps (network manager contract §4.2). Registrations are immutable,
// so a successful resolution is kept for the process lifetime; a failure is
// remembered for failedResolutionTTL.
type ManagerResolver struct {
	Reader    client.Reader
	Namespace string
	Settings  ManagerSettings

	mu            sync.Mutex
	resolution    *networkmanager.Resolution
	failure       error
	failedAt      time.Time
	registrations cache.Cache
	// now is the clock; tests replace it.
	now func() time.Time
}

func (r *ManagerResolver) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// forgetFailure makes the next Resolve read the registrations again.
func (r *ManagerResolver) forgetFailure() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failure = nil
}

// Resolve returns the resolution of the configured managers. With
// provisioning disabled it returns an empty resolution and reads nothing.
func (r *ManagerResolver) Resolve(ctx context.Context) (*networkmanager.Resolution, error) {
	if !r.Settings.ProvisioningEnabled {
		return &networkmanager.Resolution{}, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolution != nil {
		return r.resolution, nil
	}
	now := r.clock()
	if r.failure != nil && now.Sub(r.failedAt) < failedResolutionTTL {
		return nil, r.failure
	}
	res, err := r.resolve(ctx)
	if err != nil {
		r.failure, r.failedAt = err, now
		return nil, err
	}
	r.failure = nil
	r.resolution = res
	return res, nil
}

func (r *ManagerResolver) resolve(ctx context.Context) (*networkmanager.Resolution, error) {
	discovery, err := networkmanager.NewDiscovery(r.Reader, r.Namespace)
	if err != nil {
		return nil, err
	}
	res, err := discovery.Resolve(ctx, networkmanager.Selection{
		FabricManager:       r.Settings.FabricManager,
		K8sManager:          r.Settings.K8sManager,
		SecondaryK8sManager: r.Settings.SecondaryK8sManager,
		EastWestEthernet:    r.Settings.EastWestEthernet,
	})
	if err != nil {
		return nil, err
	}
	if r.Settings.DefaultRulesICMP && !res.SecurityGroupICMP() {
		return nil, errDefaultRulesICMP
	}
	// Not an error: with a wrong setting only ICMP rules are affected. Fulfillment rejects them, or accepts them and
	// the SecurityGroup becomes FAILED.
	if declared := res.SecurityGroupICMP(); declared != r.Settings.SecurityGroupICMP {
		ctrl.LoggerFrom(ctx).Info("global.networking.securityGroupICMP does not match the manager registrations",
			"setting", r.Settings.SecurityGroupICMP, "declared", declared)
	}
	return res, nil
}

// waitingForManagers is the Progressing message of a resource whose managers
// cannot be resolved yet.
func waitingForManagers(err error) string {
	return "waiting for network managers: " + err.Error()
}

// managersOf returns the manager refs a resource records, or nil without any
// manager (provisioning disabled). vmCluster is the hub that hosts the VMs: it
// selects the credential of the Kubernetes Manager tasks of a standalone
// installation. With a Fabric Manager those tasks use the deployment-wide
// credential, so no cluster is recorded.
func managersOf(res *networkmanager.Resolution, vmCluster string) *v1alpha1.NetworkManagers {
	if res == nil || (res.Fabric == nil && res.Kubernetes == nil) {
		return nil
	}
	managers := &v1alpha1.NetworkManagers{}
	if res.Fabric != nil {
		managers.Fabric = &v1alpha1.NetworkManagerRef{
			Name: res.Fabric.Name, AnsibleRole: res.Fabric.AnsibleRole,
		}
	}
	if res.Kubernetes != nil {
		managers.Kubernetes = &v1alpha1.NetworkManagerRef{
			Name: res.Kubernetes.Name, AnsibleRole: res.Kubernetes.AnsibleRole,
		}
		if res.Fabric == nil {
			managers.Kubernetes.Cluster = vmCluster
		}
	}
	return managers
}

// registrationEvents reports whether a ConfigMap event adds or removes a
// manager registration: a create or delete of a labelled ConfigMap, or an
// update that adds or removes a manager-type label.
func registrationEvents() predicate.TypedFuncs[*corev1.ConfigMap] {
	labelled := func(obj *corev1.ConfigMap) (bool, bool) {
		labels := obj.GetLabels()
		return labels[networkmanager.LabelFabricManager] == labelValueTrue, labels[networkmanager.LabelK8sManager] == labelValueTrue
	}
	isRegistration := func(obj *corev1.ConfigMap) bool {
		fabric, k8s := labelled(obj)
		return fabric || k8s
	}
	return predicate.TypedFuncs[*corev1.ConfigMap]{
		CreateFunc: func(e event.TypedCreateEvent[*corev1.ConfigMap]) bool { return isRegistration(e.Object) },
		DeleteFunc: func(e event.TypedDeleteEvent[*corev1.ConfigMap]) bool { return isRegistration(e.Object) },
		UpdateFunc: func(e event.TypedUpdateEvent[*corev1.ConfigMap]) bool {
			oldFabric, oldK8s := labelled(e.ObjectOld)
			newFabric, newK8s := labelled(e.ObjectNew)
			return oldFabric != newFabric || oldK8s != newK8s
		},
		GenericFunc: func(event.TypedGenericEvent[*corev1.ConfigMap]) bool { return false },
	}
}

// watchRegistrations makes a controller re-queue the objects that match when
// a manager registration appears or goes, so resources waiting for managers
// proceed without a restart. With provisioning disabled nothing is watched.
// The ConfigMaps are watched through one cache limited to the registration
// namespace, so the operator needs ConfigMap read access only there.
func (r *ManagerResolver) watchRegistrations(
	localMgr ctrl.Manager, b *builder.Builder, c client.Reader, namespace string,
	newList func() client.ObjectList, match func(client.Object) bool,
) (*builder.Builder, error) {
	if !r.Settings.ProvisioningEnabled {
		return b, nil
	}
	registrations, err := r.registrationCache(localMgr)
	if err != nil {
		return nil, err
	}
	enqueue := handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, _ *corev1.ConfigMap) []reconcile.Request {
		r.forgetFailure()
		return requestsWhere(ctx, c, namespace, newList, match)
	})
	return b.WatchesRawSource(source.Kind(registrations, &corev1.ConfigMap{}, enqueue, registrationEvents())), nil
}

func (r *ManagerResolver) registrationCache(localMgr ctrl.Manager) (cache.Cache, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.registrations != nil {
		return r.registrations, nil
	}
	registrations, err := cache.New(localMgr.GetConfig(), cache.Options{
		Scheme:            localMgr.GetScheme(),
		Mapper:            localMgr.GetRESTMapper(),
		DefaultNamespaces: map[string]cache.Config{r.Namespace: {}},
	})
	if err != nil {
		return nil, fmt.Errorf("creating the registration ConfigMap cache: %w", err)
	}
	if err := localMgr.Add(registrations); err != nil {
		return nil, err
	}
	r.registrations = registrations
	return registrations, nil
}

// CheckRecordedManagers refuses manager names that differ from the ones the
// existing VirtualNetworks and ExternalIPPools recorded at create: their tasks
// must keep running on the same managers. CRs without recorded managers are
// ignored; with provisioning disabled nothing is checked.
func CheckRecordedManagers(ctx context.Context, reader client.Reader, namespace string, s ManagerSettings) error {
	if !s.ProvisioningEnabled {
		return nil
	}
	changed := func(setting, kind, name, old string) error {
		return fmt.Errorf("global.networking.%s cannot change while networking resources exist: %s %s records %s",
			setting, kind, name, old)
	}
	vns := &v1alpha1.VirtualNetworkList{}
	if err := reader.List(ctx, vns, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("listing VirtualNetworks: %w", err)
	}
	for i := range vns.Items {
		vn := &vns.Items[i]
		m := vn.Status.NetworkManagers
		if m == nil {
			continue
		}
		recordedFabric := ""
		if m.Fabric != nil {
			recordedFabric = m.Fabric.Name
		}
		if recordedFabric != s.FabricManager {
			if recordedFabric == "" {
				recordedFabric = "no Fabric Manager"
			}
			return changed("fabricManager", kindVirtualNetwork, vn.Name, recordedFabric)
		}
		recordedK8s := ""
		if m.Kubernetes != nil {
			recordedK8s = m.Kubernetes.Name
		}
		if recordedK8s != s.K8sManager {
			if recordedK8s == "" {
				recordedK8s = "no Kubernetes Manager"
			}
			return changed("k8sManager", kindVirtualNetwork, vn.Name, recordedK8s)
		}
	}
	pools := &v1alpha1.ExternalIPPoolList{}
	if err := reader.List(ctx, pools, client.InNamespace(namespace)); err != nil {
		return fmt.Errorf("listing ExternalIPPools: %w", err)
	}
	for i := range pools.Items {
		pool := &pools.Items[i]
		if m := pool.Status.NetworkManagers; m != nil && m.Fabric != nil && m.Fabric.Name != s.FabricManager {
			return changed("fabricManager", kindExternalIPPool, pool.Name, m.Fabric.Name)
		}
	}
	return nil
}
