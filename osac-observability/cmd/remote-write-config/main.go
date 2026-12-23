// Command remote-write-config upserts OSAC's remote-write settings into the
// management cluster's monitoring ConfigMaps. It keeps the platform
// Prometheus remote-write in cluster-monitoring-config, enables user workload
// monitoring, copies the service CA into the UWM namespace, and writes the UWM
// remote-write. When observability is disabled it removes only the keys and
// objects OSAC owns; it never disables UWM, which other users can rely on.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/osac-project/osac/osac-observability/internal/remotewrite"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const (
	defaultNamespace              = "openshift-monitoring"
	defaultName                   = "cluster-monitoring-config"
	defaultUWMNamespace           = "openshift-user-workload-monitoring"
	defaultUWMName                = "user-workload-monitoring-config"
	defaultUWMRemoteWriteCASecret = "osac-observability-uwm-ca"
	defaultUWMRemoteWriteCAKey    = "ca.crt"
	defaultServiceMonitorCAConfig = "osac-observability-uwm-ca"
	defaultServiceMonitorCAKey    = "service-ca.crt"
	defaultCASourceNamespace      = "openshift-monitoring"
	defaultCASourceName           = "serving-certs-ca-bundle"
	defaultCASourceKey            = "service-ca.crt"
	defaultReceiveURL             = "https://thanos-receive.osac-observability.svc.cluster.local:19291/api/v1/receive"
	defaultPlatformNamespaces     = `["osac","osac-csi","osac-observability"]`
	// Metric families only a Cloud Provider Admin may read. Every stored series
	// is stamped from this list, and the admin query gate enforces it.
	defaultProviderMetrics = `["osac_metering_.*"]`
	// First-stage collection policy: keep every scraped series. An empty keep
	// list means allow-all; per-family allow and drop lists arrive as values
	// once the collection policy is decided.
	defaultKeepMetricFamilies = `[]`
	defaultDropMetricFamilies = `[]`
	dataKey                   = "config.yaml"
)

type config struct {
	Cutover                   bool
	Enabled                   bool
	ReceiveURL                string
	PlatformNamespaces        []string
	ProviderMetrics           []string
	KeepMetricFamilies        []string
	DropMetricFamilies        []string
	Namespace                 string
	Name                      string
	UWMNamespace              string
	UWMName                   string
	UWMRemoteWriteCASecret    string
	UWMRemoteWriteCAKey       string
	ServiceMonitorCANamespace string
	ServiceMonitorCAConfigMap string
	ServiceMonitorCAKey       string
	CASourceNamespace         string
	CASourceName              string
	CASourceKey               string
}

func main() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	restConfig, err := rest.InClusterConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "in-cluster configuration: %v\n", err)
		os.Exit(1)
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "kubernetes client: %v\n", err)
		os.Exit(1)
	}
	if err := run(context.Background(), client, cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{
		ReceiveURL:                defaultReceiveURL,
		Namespace:                 valueOr(getenv, "OBS_CONFIGMAP_NAMESPACE", defaultNamespace),
		Name:                      valueOr(getenv, "OBS_CONFIGMAP_NAME", defaultName),
		UWMNamespace:              valueOr(getenv, "OBS_UWM_NAMESPACE", defaultUWMNamespace),
		UWMName:                   valueOr(getenv, "OBS_UWM_CONFIGMAP", defaultUWMName),
		UWMRemoteWriteCASecret:    valueOr(getenv, "OBS_UWM_CA_SECRET", defaultUWMRemoteWriteCASecret),
		UWMRemoteWriteCAKey:       valueOr(getenv, "OBS_UWM_CA_KEY", defaultUWMRemoteWriteCAKey),
		ServiceMonitorCANamespace: valueOr(getenv, "OBS_SM_CA_NAMESPACE", "osac"),
		ServiceMonitorCAConfigMap: valueOr(getenv, "OBS_SM_CA_CONFIGMAP", defaultServiceMonitorCAConfig),
		ServiceMonitorCAKey:       valueOr(getenv, "OBS_SM_CA_KEY", defaultServiceMonitorCAKey),
		CASourceNamespace:         valueOr(getenv, "OBS_CA_CONFIGMAP_NAMESPACE", defaultCASourceNamespace),
		CASourceName:              valueOr(getenv, "OBS_CA_CONFIGMAP_NAME", defaultCASourceName),
		CASourceKey:               valueOr(getenv, "OBS_CA_CONFIGMAP_KEY", defaultCASourceKey),
	}
	enabled, err := strconv.ParseBool(valueOr(getenv, "OBSERVABILITY_ENABLED", "false"))
	if err != nil {
		return config{}, fmt.Errorf("OBSERVABILITY_ENABLED: %w", err)
	}
	cfg.Enabled = enabled
	if confirmation := getenv("OBS_ACM_CUTOVER"); confirmation != "" {
		if confirmation != "replacement-and-ownership-verified" || enabled || getenv("OBS_RECEIVE_URL") == "" {
			return config{}, fmt.Errorf("OBS_ACM_CUTOVER requires replacement-and-ownership-verified, disabled standalone writes and explicit OBS_RECEIVE_URL")
		}
		cfg.Cutover = true
	}
	if value := getenv("OBS_RECEIVE_URL"); value != "" {
		cfg.ReceiveURL = value
	}
	namespaces := valueOr(getenv, "OBS_PLATFORM_NAMESPACES", defaultPlatformNamespaces)
	if err := json.Unmarshal([]byte(namespaces), &cfg.PlatformNamespaces); err != nil {
		return config{}, fmt.Errorf("OBS_PLATFORM_NAMESPACES: %w", err)
	}
	if len(cfg.PlatformNamespaces) == 0 {
		return config{}, fmt.Errorf("OBS_PLATFORM_NAMESPACES must list at least one namespace")
	}
	provider := valueOr(getenv, "OBS_PROVIDER_METRICS", defaultProviderMetrics)
	if err := json.Unmarshal([]byte(provider), &cfg.ProviderMetrics); err != nil {
		return config{}, fmt.Errorf("OBS_PROVIDER_METRICS: %w", err)
	}
	keep := valueOr(getenv, "OBS_KEEP_METRIC_FAMILIES", defaultKeepMetricFamilies)
	if err := json.Unmarshal([]byte(keep), &cfg.KeepMetricFamilies); err != nil {
		return config{}, fmt.Errorf("OBS_KEEP_METRIC_FAMILIES: %w", err)
	}
	drop := valueOr(getenv, "OBS_DROP_METRIC_FAMILIES", defaultDropMetricFamilies)
	if err := json.Unmarshal([]byte(drop), &cfg.DropMetricFamilies); err != nil {
		return config{}, fmt.Errorf("OBS_DROP_METRIC_FAMILIES: %w", err)
	}
	return cfg, nil
}

func valueOr(getenv func(string) string, name, fallback string) string {
	if value := getenv(name); value != "" {
		return value
	}
	return fallback
}

func (cfg config) options() remotewrite.Options {
	return remotewrite.Options{
		Enabled:                cfg.Enabled,
		EnableUserWorkload:     cfg.Enabled,
		ReceiveURL:             cfg.ReceiveURL,
		PlatformNamespaces:     cfg.PlatformNamespaces,
		ProviderMetrics:        cfg.ProviderMetrics,
		KeepMetricFamilies:     cfg.KeepMetricFamilies,
		DropMetricFamilies:     cfg.DropMetricFamilies,
		UWMRemoteWriteCASecret: cfg.UWMRemoteWriteCASecret,
		UWMRemoteWriteCAKey:    cfg.UWMRemoteWriteCAKey,
	}
}

// updateAttempts bounds the read-merge-update loop. Another writer (the
// cluster monitoring operator or an administrator) can change the ConfigMap
// between the read and the update; a conflict is retried, but the Job's
// backoffLimit stays low so a persistent conflict still fails the release.
const updateAttempts = 3

func run(ctx context.Context, client kubernetes.Interface, cfg config) error {
	if cfg.Cutover {
		for _, target := range []struct{ namespace, name, section string }{
			{cfg.Namespace, cfg.Name, "prometheusK8s"},
			{cfg.UWMNamespace, cfg.UWMName, "prometheus"},
		} {
			if err := upsertConfigMap(ctx, client, target.namespace, target.name, false, false, func(data []byte) ([]byte, error) {
				return remotewrite.RemoveWriter(data, target.section, cfg.ReceiveURL)
			}); err != nil {
				return err
			}
		}
		return nil
	}
	if err := upsertConfigMap(ctx, client, cfg.Namespace, cfg.Name, cfg.Enabled, false, func(data []byte) ([]byte, error) {
		return remotewrite.Merge(data, cfg.options())
	}); err != nil {
		return err
	}

	if !cfg.Enabled {
		// Remove the remote-write entry that references the CA before deleting
		// the CA objects: a failed UWM update must not leave its config
		// pointing at a Secret that no longer exists.
		if err := upsertConfigMap(ctx, client, cfg.UWMNamespace, cfg.UWMName, false, true, func(data []byte) ([]byte, error) {
			return remotewrite.MergeUserWorkload(data, cfg.options())
		}); err != nil {
			return err
		}
		if err := deleteCAConfigMap(ctx, client, cfg); err != nil {
			return err
		}
		return deleteCASecret(ctx, client, cfg)
	}

	if err := upsertCAConfigMap(ctx, client, cfg); err != nil {
		return err
	}
	if err := upsertCASecret(ctx, client, cfg); err != nil {
		return err
	}
	return upsertConfigMap(ctx, client, cfg.UWMNamespace, cfg.UWMName, true, true, func(data []byte) ([]byte, error) {
		return remotewrite.MergeUserWorkload(data, cfg.options())
	})
}

func upsertConfigMap(ctx context.Context, client kubernetes.Interface, namespace, name string, enabled, createIfMissing bool, merge func([]byte) ([]byte, error)) error {
	configMaps := client.CoreV1().ConfigMaps(namespace)
	cm, err := configMaps.Get(ctx, name, metav1.GetOptions{})
	create := false
	if apierrors.IsNotFound(err) {
		if !enabled {
			return nil
		}
		if !createIfMissing {
			// Cluster monitoring owns this ConfigMap. Creating it here would
			// bypass its own defaults and hide a cluster that never enabled
			// monitoring, so report the missing prerequisite instead.
			return fmt.Errorf("ConfigMap %s/%s not found: enable cluster monitoring before enabling OSAC observability", namespace, name)
		}
		cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
		create = true
	} else if err != nil {
		return fmt.Errorf("read ConfigMap %s/%s: %w", namespace, name, err)
	}

	for attempt := 1; ; attempt++ {
		data := ""
		if cm.Data != nil {
			data = cm.Data[dataKey]
		}
		merged, err := merge([]byte(data))
		if err != nil {
			return err
		}
		if !create && string(merged) == data {
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[dataKey] = string(merged)
		if create {
			if _, err := configMaps.Create(ctx, cm, metav1.CreateOptions{}); err != nil {
				if apierrors.IsAlreadyExists(err) && attempt < updateAttempts {
					cm, err = configMaps.Get(ctx, name, metav1.GetOptions{})
					if err != nil {
						return fmt.Errorf("read ConfigMap %s/%s after it appeared: %w", namespace, name, err)
					}
					create = false
					continue
				}
				return fmt.Errorf("create ConfigMap %s/%s: %w", namespace, name, err)
			}
			return nil
		}
		if _, err := configMaps.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
			if !apierrors.IsConflict(err) || attempt == updateAttempts {
				return fmt.Errorf("update ConfigMap %s/%s: %w", namespace, name, err)
			}
			// Re-read the object the other writer changed and merge again.
			cm, err = configMaps.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return fmt.Errorf("read ConfigMap %s/%s after a conflict: %w", namespace, name, err)
			}
			continue
		}
		return nil
	}
}

func serviceCA(ctx context.Context, client kubernetes.Interface, cfg config) (string, error) {
	source, err := client.CoreV1().ConfigMaps(cfg.CASourceNamespace).Get(ctx, cfg.CASourceName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read service CA ConfigMap %s/%s: %w", cfg.CASourceNamespace, cfg.CASourceName, err)
	}
	ca := source.Data[cfg.CASourceKey]
	if ca == "" {
		return "", fmt.Errorf("service CA ConfigMap %s/%s has no %q key", cfg.CASourceNamespace, cfg.CASourceName, cfg.CASourceKey)
	}
	return ca, nil
}

func upsertCAConfigMap(ctx context.Context, client kubernetes.Interface, cfg config) error {
	if cfg.ServiceMonitorCANamespace == "" {
		return nil
	}
	ca, err := serviceCA(ctx, client, cfg)
	if err != nil {
		return err
	}
	configMaps := client.CoreV1().ConfigMaps(cfg.ServiceMonitorCANamespace)
	desired := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: cfg.ServiceMonitorCAConfigMap, Namespace: cfg.ServiceMonitorCANamespace},
		Data:       map[string]string{cfg.ServiceMonitorCAKey: ca},
	}
	existing, err := configMaps.Get(ctx, cfg.ServiceMonitorCAConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := configMaps.Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create ServiceMonitor CA ConfigMap %s/%s: %w", cfg.ServiceMonitorCANamespace, cfg.ServiceMonitorCAConfigMap, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read ServiceMonitor CA ConfigMap %s/%s: %w", cfg.ServiceMonitorCANamespace, cfg.ServiceMonitorCAConfigMap, err)
	}
	existing.Data = desired.Data
	if _, err := configMaps.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update ServiceMonitor CA ConfigMap %s/%s: %w", cfg.ServiceMonitorCANamespace, cfg.ServiceMonitorCAConfigMap, err)
	}
	return nil
}

func deleteCAConfigMap(ctx context.Context, client kubernetes.Interface, cfg config) error {
	if cfg.ServiceMonitorCANamespace == "" {
		return nil
	}
	configMaps := client.CoreV1().ConfigMaps(cfg.ServiceMonitorCANamespace)
	if _, err := configMaps.Get(ctx, cfg.ServiceMonitorCAConfigMap, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read ServiceMonitor CA ConfigMap %s/%s: %w", cfg.ServiceMonitorCANamespace, cfg.ServiceMonitorCAConfigMap, err)
	}
	if err := configMaps.Delete(ctx, cfg.ServiceMonitorCAConfigMap, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete ServiceMonitor CA ConfigMap %s/%s: %w", cfg.ServiceMonitorCANamespace, cfg.ServiceMonitorCAConfigMap, err)
	}
	return nil
}

func upsertCASecret(ctx context.Context, client kubernetes.Interface, cfg config) error {
	ca, err := serviceCA(ctx, client, cfg)
	if err != nil {
		return err
	}
	secrets := client.CoreV1().Secrets(cfg.UWMNamespace)
	desired := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: cfg.UWMRemoteWriteCASecret, Namespace: cfg.UWMNamespace},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{cfg.UWMRemoteWriteCAKey: []byte(ca)},
	}
	existing, err := secrets.Get(ctx, cfg.UWMRemoteWriteCASecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := secrets.Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create service CA Secret %s/%s: %w", cfg.UWMNamespace, cfg.UWMRemoteWriteCASecret, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read service CA Secret %s/%s: %w", cfg.UWMNamespace, cfg.UWMRemoteWriteCASecret, err)
	}
	existing.Type = desired.Type
	existing.Data = desired.Data
	if _, err := secrets.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update service CA Secret %s/%s: %w", cfg.UWMNamespace, cfg.UWMRemoteWriteCASecret, err)
	}
	return nil
}

func deleteCASecret(ctx context.Context, client kubernetes.Interface, cfg config) error {
	secrets := client.CoreV1().Secrets(cfg.UWMNamespace)
	if _, err := secrets.Get(ctx, cfg.UWMRemoteWriteCASecret, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read service CA Secret %s/%s: %w", cfg.UWMNamespace, cfg.UWMRemoteWriteCASecret, err)
	}
	if err := secrets.Delete(ctx, cfg.UWMRemoteWriteCASecret, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete service CA Secret %s/%s: %w", cfg.UWMNamespace, cfg.UWMRemoteWriteCASecret, err)
	}
	return nil
}
