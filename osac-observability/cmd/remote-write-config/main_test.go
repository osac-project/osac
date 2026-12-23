package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/osac-project/osac/osac-observability/internal/remotewrite"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestACMCutoverPreservesOtherWriters(t *testing.T) {
	env := map[string]string{"OBS_ACM_CUTOVER": "replacement-and-ownership-verified"}
	get := func(k string) string { return env[k] }
	if _, err := loadConfig(get); err == nil {
		t.Fatal("accepted implicit prior URL")
	}
	env["OBS_RECEIVE_URL"] = defaultReceiveURL
	cfg, err := loadConfig(get)
	if err != nil {
		t.Fatal(err)
	}
	const writers = `
  externalLabels: {managed_by: osac}
  remoteWrite:
    - {name: team, url: https://team}
    - {name: osac, url: ` + defaultReceiveURL + `}
`
	client := fake.NewSimpleClientset(existingConfigMap("enableUserWorkload: true\nprometheusK8s:"+writers),
		existingUWMConfigMap("prometheus:"+writers), existingCASecret(), caSourceConfigMap())
	ctx := context.Background()
	for i := range 2 {
		client.ClearActions()
		if err := run(ctx, client, cfg); err != nil {
			t.Fatal(err)
		}
		for _, a := range client.Actions() {
			if a.GetResource().Resource != "configmaps" || (a.GetVerb() != "get" && (i != 0 || a.GetVerb() != "update")) {
				t.Fatalf("unexpected action %v", a)
			}
		}
		for ns, name := range map[string]string{cfg.Namespace: cfg.Name, cfg.UWMNamespace: cfg.UWMName} {
			cm, err := client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			data := cm.Data[dataKey]
			if strings.Contains(data, defaultReceiveURL) || !strings.Contains(data, "https://team") ||
				!strings.Contains(data, "managed_by: osac") || (ns == cfg.Namespace && !strings.Contains(data, "enableUserWorkload: true")) {
				t.Fatal(data)
			}
		}
	}
	if err := run(ctx, client, testConfig(true)); err != nil {
		t.Fatal(err)
	}
	for ns, name := range map[string]string{cfg.Namespace: cfg.Name, cfg.UWMNamespace: cfg.UWMName} {
		cm, err := client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		data := cm.Data[dataKey]
		if strings.Count(data, defaultReceiveURL) != 1 || !strings.Contains(data, "https://team") ||
			(ns == cfg.Namespace && !strings.Contains(data, "enableUserWorkload: true")) {
			t.Fatalf("incomplete rollback in %s: %s", name, data)
		}
	}
	secret, err := client.CoreV1().Secrets(cfg.UWMNamespace).Get(ctx, cfg.UWMRemoteWriteCASecret, metav1.GetOptions{})
	if err != nil || string(secret.Data[cfg.UWMRemoteWriteCAKey]) != "test-ca" {
		t.Fatalf("UWM trust not restored: %v", err)
	}
	ca, err := client.CoreV1().ConfigMaps(cfg.ServiceMonitorCANamespace).Get(ctx, cfg.ServiceMonitorCAConfigMap, metav1.GetOptions{})
	if err != nil || ca.Data[cfg.ServiceMonitorCAKey] != "test-ca" {
		t.Fatalf("ServiceMonitor trust not restored: %v", err)
	}
}

func testConfig(enabled bool) config {
	return config{
		Enabled:                   enabled,
		ReceiveURL:                defaultReceiveURL,
		PlatformNamespaces:        []string{"osac", "osac-csi", "osac-observability"},
		ProviderMetrics:           []string{"osac_metering_.*"},
		Namespace:                 defaultNamespace,
		Name:                      defaultName,
		UWMNamespace:              defaultUWMNamespace,
		UWMName:                   defaultUWMName,
		UWMRemoteWriteCASecret:    defaultUWMRemoteWriteCASecret,
		UWMRemoteWriteCAKey:       defaultUWMRemoteWriteCAKey,
		ServiceMonitorCANamespace: "osac",
		ServiceMonitorCAConfigMap: defaultServiceMonitorCAConfig,
		ServiceMonitorCAKey:       defaultServiceMonitorCAKey,
		CASourceNamespace:         defaultCASourceNamespace,
		CASourceName:              defaultCASourceName,
		CASourceKey:               defaultCASourceKey,
	}
}

func existingConfigMap(configYAML string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: defaultName, Namespace: defaultNamespace},
		Data:       map[string]string{dataKey: configYAML},
	}
}

func existingUWMConfigMap(configYAML string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: defaultUWMName, Namespace: defaultUWMNamespace},
		Data:       map[string]string{dataKey: configYAML},
	}
}

func caSourceConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: defaultCASourceName, Namespace: defaultCASourceNamespace},
		Data:       map[string]string{defaultCASourceKey: "test-ca"},
	}
}

func existingCASecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: defaultUWMRemoteWriteCASecret, Namespace: defaultUWMNamespace},
		Data:       map[string][]byte{defaultUWMRemoteWriteCAKey: []byte("old-ca")},
	}
}

func TestRunLeavesMissingConfigMapsAloneWhenDisabled(t *testing.T) {
	client := fake.NewSimpleClientset()
	if err := run(context.Background(), client, testConfig(false)); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, tc := range []struct {
		namespace, name string
	}{
		{defaultNamespace, defaultName},
		{defaultUWMNamespace, defaultUWMName},
	} {
		_, err := client.CoreV1().ConfigMaps(tc.namespace).Get(context.Background(), tc.name, metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			t.Fatalf("expected no %s/%s ConfigMap, got error %v", tc.namespace, tc.name, err)
		}
	}
	_, err := client.CoreV1().Secrets(defaultUWMNamespace).Get(context.Background(), defaultUWMRemoteWriteCASecret, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected no CA Secret, got error %v", err)
	}
	_, err = client.CoreV1().ConfigMaps("osac").Get(context.Background(), defaultServiceMonitorCAConfig, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected no ServiceMonitor CA ConfigMap, got error %v", err)
	}
}

// TestRunFailsWhenTheConfigMapIsMissing pins that cluster monitoring owns the
// ConfigMap. Without it there is nowhere to enable remote write, and inventing
// one would make the install look successful while the cluster scrapes nothing.
func TestRunFailsWhenTheConfigMapIsMissing(t *testing.T) {
	client := fake.NewSimpleClientset()
	err := run(context.Background(), client, testConfig(true))
	if err == nil {
		t.Fatal("expected an error for a missing cluster-monitoring-config")
	}
	if !strings.Contains(err.Error(), "cluster-monitoring-config") {
		t.Fatalf("error does not name the ConfigMap: %v", err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() == "create" {
			t.Fatalf("run created %s %s", action.GetResource().Resource, action.GetSubresource())
		}
	}
}

func TestRunWritesBothRemoteWritesAndTheCASecret(t *testing.T) {
	client := fake.NewSimpleClientset(existingConfigMap("prometheusK8s:\n  retention: 15d\n"), caSourceConfigMap())
	if err := run(context.Background(), client, testConfig(true)); err != nil {
		t.Fatalf("run: %v", err)
	}

	cmo, err := client.CoreV1().ConfigMaps(defaultNamespace).Get(context.Background(), defaultName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get cluster-monitoring-config: %v", err)
	}
	for _, wanted := range []string{"enableUserWorkload: true", "name: osac", "osac_cluster: management"} {
		if !strings.Contains(cmo.Data[dataKey], wanted) {
			t.Fatalf("cluster-monitoring-config lacks %q:\n%s", wanted, cmo.Data[dataKey])
		}
	}
	if strings.Contains(cmo.Data[dataKey], "prometheusK8s:\n  enableUserWorkload") {
		t.Fatalf("enableUserWorkload was written under prometheusK8s:\n%s", cmo.Data[dataKey])
	}

	uwm, err := client.CoreV1().ConfigMaps(defaultUWMNamespace).Get(context.Background(), defaultUWMName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get user-workload-monitoring-config: %v", err)
	}
	for _, wanted := range []string{"name: osac", "osac_cluster: management", "name: " + defaultUWMRemoteWriteCASecret} {
		if !strings.Contains(uwm.Data[dataKey], wanted) {
			t.Fatalf("user-workload-monitoring-config lacks %q:\n%s", wanted, uwm.Data[dataKey])
		}
	}

	secret, err := client.CoreV1().Secrets(defaultUWMNamespace).Get(context.Background(), defaultUWMRemoteWriteCASecret, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get CA Secret: %v", err)
	}
	if got := string(secret.Data[defaultUWMRemoteWriteCAKey]); got != "test-ca" {
		t.Fatalf("CA Secret = %q, want test-ca", got)
	}

	caCM, err := client.CoreV1().ConfigMaps("osac").Get(context.Background(), defaultServiceMonitorCAConfig, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get ServiceMonitor CA ConfigMap: %v", err)
	}
	if got := caCM.Data[defaultServiceMonitorCAKey]; got != "test-ca" {
		t.Fatalf("ServiceMonitor CA ConfigMap = %q, want test-ca", got)
	}
}

func TestRunPreservesOtherDataKeysAndUserWorkload(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: defaultName, Namespace: defaultNamespace},
		Data: map[string]string{
			dataKey:    "prometheusK8s:\n  retention: 15d\n  scrapeInterval: 15s\n",
			"other.md": "untouched",
		},
	}, caSourceConfigMap())
	if err := run(context.Background(), client, testConfig(true)); err != nil {
		t.Fatalf("run: %v", err)
	}
	cmo, err := client.CoreV1().ConfigMaps(defaultNamespace).Get(context.Background(), defaultName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get ConfigMap: %v", err)
	}
	if cmo.Data["other.md"] != "untouched" {
		t.Fatalf("other data key changed: %v", cmo.Data)
	}
	for _, wanted := range []string{"enableUserWorkload: true", "retention: 15d", "scrapeInterval: 15s"} {
		if !strings.Contains(cmo.Data[dataKey], wanted) {
			t.Fatalf("cluster-monitoring-config lacks %q:\n%s", wanted, cmo.Data[dataKey])
		}
	}
	if strings.Contains(cmo.Data[dataKey], "userWorkloadMonitoring") {
		t.Fatalf("userWorkloadMonitoring was written:\n%s", cmo.Data[dataKey])
	}
}

func TestRunStopsOnAConflictWithoutUpdating(t *testing.T) {
	current := "prometheusK8s:\n  remoteWrite:\n    - name: guest\n      url: " + defaultReceiveURL + "\n"
	client := fake.NewSimpleClientset(existingConfigMap(current), caSourceConfigMap())
	err := run(context.Background(), client, testConfig(true))
	if !errors.Is(err, remotewrite.ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() == "update" || action.GetVerb() == "create" {
			t.Fatalf("a conflict still wrote: %v", action)
		}
	}
	cm, getErr := client.CoreV1().ConfigMaps(defaultNamespace).Get(context.Background(), defaultName, metav1.GetOptions{})
	if getErr != nil {
		t.Fatalf("get ConfigMap: %v", getErr)
	}
	if cm.Data[dataKey] != current {
		t.Fatalf("ConfigMap changed on conflict:\n%s", cm.Data[dataKey])
	}
}

func TestRunRemovesOwnedKeysFromBothConfigMapsWhenDisabled(t *testing.T) {
	cmo := "enableUserWorkload: true\nprometheusK8s:\n  externalLabels:\n    osac_cluster: management\n    managed_by: osac\n  remoteWrite:\n    - name: osac\n      url: https://old.example.com/api/v1/receive\n    - name: guest\n      url: https://guest.example.com/api/v1/receive\n"
	uwm := "prometheus:\n  externalLabels:\n    osac_cluster: management\n    managed_by: osac\n    region: us-east-1\n  remoteWrite:\n    - name: osac\n      url: https://old.example.com/api/v1/receive\n    - name: guest\n      url: https://guest.example.com/api/v1/receive\n"
	client := fake.NewSimpleClientset(existingConfigMap(cmo), existingUWMConfigMap(uwm), existingCASecret())
	if err := run(context.Background(), client, testConfig(false)); err != nil {
		t.Fatalf("run: %v", err)
	}

	cmoCM, err := client.CoreV1().ConfigMaps(defaultNamespace).Get(context.Background(), defaultName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get cluster-monitoring-config: %v", err)
	}
	for _, unwanted := range []string{"osac_cluster: management", "managed_by: osac", "name: osac"} {
		if strings.Contains(cmoCM.Data[dataKey], unwanted) {
			t.Fatalf("%q survived the CMO disable path:\n%s", unwanted, cmoCM.Data[dataKey])
		}
	}
	for _, wanted := range []string{"enableUserWorkload: true", "name: guest"} {
		if !strings.Contains(cmoCM.Data[dataKey], wanted) {
			t.Fatalf("%q did not survive the CMO disable path:\n%s", wanted, cmoCM.Data[dataKey])
		}
	}

	uwmCM, err := client.CoreV1().ConfigMaps(defaultUWMNamespace).Get(context.Background(), defaultUWMName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get user-workload-monitoring-config: %v", err)
	}
	for _, unwanted := range []string{"osac_cluster: management", "managed_by: osac", "name: osac"} {
		if strings.Contains(uwmCM.Data[dataKey], unwanted) {
			t.Fatalf("%q survived the UWM disable path:\n%s", unwanted, uwmCM.Data[dataKey])
		}
	}
	for _, wanted := range []string{"region: us-east-1", "name: guest"} {
		if !strings.Contains(uwmCM.Data[dataKey], wanted) {
			t.Fatalf("%q did not survive the UWM disable path:\n%s", wanted, uwmCM.Data[dataKey])
		}
	}

	_, err = client.CoreV1().Secrets(defaultUWMNamespace).Get(context.Background(), defaultUWMRemoteWriteCASecret, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("CA Secret was not removed: %v", err)
	}
	_, err = client.CoreV1().ConfigMaps("osac").Get(context.Background(), defaultServiceMonitorCAConfig, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("ServiceMonitor CA ConfigMap was not removed: %v", err)
	}
}

func TestRunDoesNotWriteWhenNothingChanged(t *testing.T) {
	client := fake.NewSimpleClientset(existingConfigMap("prometheusK8s:\n  retention: 15d\n"))
	if err := run(context.Background(), client, testConfig(false)); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() == "update" || action.GetVerb() == "patch" || action.GetVerb() == "create" || action.GetVerb() == "delete" {
			t.Fatalf("no-op disable path wrote: %v", action)
		}
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(func(string) string { return "" })
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Enabled || cfg.Namespace != defaultNamespace || cfg.Name != defaultName {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.UWMNamespace != defaultUWMNamespace || cfg.UWMName != defaultUWMName {
		t.Fatalf("unexpected UWM defaults: %+v", cfg)
	}
	if cfg.UWMRemoteWriteCASecret != defaultUWMRemoteWriteCASecret || cfg.UWMRemoteWriteCAKey != defaultUWMRemoteWriteCAKey {
		t.Fatalf("unexpected UWM CA defaults: %+v", cfg)
	}
	if cfg.ServiceMonitorCANamespace != "osac" || cfg.ServiceMonitorCAConfigMap != defaultServiceMonitorCAConfig || cfg.ServiceMonitorCAKey != defaultServiceMonitorCAKey {
		t.Fatalf("unexpected ServiceMonitor CA defaults: %+v", cfg)
	}
	if cfg.CASourceNamespace != defaultCASourceNamespace || cfg.CASourceName != defaultCASourceName || cfg.CASourceKey != defaultCASourceKey {
		t.Fatalf("unexpected CA source defaults: %+v", cfg)
	}
	if cfg.ReceiveURL != defaultReceiveURL {
		t.Fatalf("unexpected payload defaults: %+v", cfg)
	}
	if len(cfg.PlatformNamespaces) != 3 {
		t.Fatalf("platform namespaces = %v", cfg.PlatformNamespaces)
	}
}

func TestLoadConfigRejectsMalformedNamespaces(t *testing.T) {
	_, err := loadConfig(func(name string) string {
		if name == "OBS_PLATFORM_NAMESPACES" {
			return "osac"
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected an error for a non-JSON namespace list")
	}
}
