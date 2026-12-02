package remotewrite

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func testUWMOptions(enabled bool) Options {
	return Options{
		Enabled:                enabled,
		EnableUserWorkload:     enabled,
		ReceiveURL:             testReceiveURL,
		PlatformNamespaces:     []string{"osac", "osac-csi", "osac-observability"},
		ProviderMetrics:        []string{"osac_metering_.*"},
		UWMRemoteWriteCASecret: "osac-observability-uwm-ca",
		UWMRemoteWriteCAKey:    "ca.crt",
	}
}

func prometheusUWM(t *testing.T, data []byte) map[string]any {
	t.Helper()
	doc := parseDocument(t, data)
	prom, ok := doc["prometheus"].(map[string]any)
	if !ok {
		t.Fatalf("no prometheus block in:\n%s", data)
	}
	return prom
}

// expectedUWMPayload is the user-workload remote-write entry, with the
// platform namespace list rendered from the options.
func expectedUWMPayload() map[string]any {
	raw := fmt.Sprintf(`prometheus:
  externalLabels:
    osac_cluster: management
    managed_by: osac
  remoteWrite:
    - name: osac
      url: %s
      tlsConfig:
        ca:
          secret:
            name: osac-observability-uwm-ca
            key: ca.crt
      writeRelabelConfigs:
        - action: labeldrop
          regex: prometheus_replica
        - action: replace
          sourceLabels: [__name__]
          targetLabel: __tmp_keep
          regex: 'kube_(node|persistentvolume)_.*|kube_persistentvolumeclaim_.*|kube_pod_spec_volumes_persistentvolumeclaims_info'
          replacement: keep
        - action: replace
          sourceLabels: [__name__, namespace]
          separator: ';'
          targetLabel: __tmp_keep
          regex: 'kube_pod_.*;%s'
          replacement: keep
        - action: drop
          sourceLabels: [__name__, __tmp_keep]
          separator: ';'
          regex: 'kube_.*;'
        - action: labeldrop
          regex: __tmp_keep
        - action: replace
          sourceLabels: [__name__, namespace]
          separator: ';'
          targetLabel: __tmp_keep
          regex: 'container_.*;%s'
          replacement: keep
        - action: drop
          sourceLabels: [__name__, __tmp_keep]
          separator: ';'
          regex: 'container_.*;'
        - action: labeldrop
          regex: __tmp_keep
        - action: drop
          sourceLabels: [__name__]
          regex: kserve_.*|vllm_.*|dcgm_.*
        - action: replace
          targetLabel: visibility
          replacement: platform
        - action: replace
          sourceLabels: [__name__]
          targetLabel: visibility
          regex: (osac_metering_.*)
          replacement: provider
        - action: replace
          sourceLabels: [namespace]
          targetLabel: __tmp_osac_ns
          regex: '%s'
          replacement: keep
        - action: drop
          sourceLabels: [namespace, __tmp_osac_ns]
          separator: ';'
          regex: '.+;'
        - action: labeldrop
          regex: __tmp_osac_ns
`, testReceiveURL, testNamespace, testNamespace, testNamespace)
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		panic(err)
	}
	return doc
}

func TestMergeUserWorkloadEmptyEnabledWritesTheFullPayload(t *testing.T) {
	out, err := MergeUserWorkload(nil, testUWMOptions(true))
	if err != nil {
		t.Fatalf("MergeUserWorkload: %v", err)
	}
	got := parseDocument(t, out)
	want := expectedUWMPayload()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestMergeUserWorkloadTrustsTheServiceCAThroughASecretReference(t *testing.T) {
	out, err := MergeUserWorkload(nil, testUWMOptions(true))
	if err != nil {
		t.Fatalf("MergeUserWorkload: %v", err)
	}
	entry := prometheusUWM(t, out)["remoteWrite"].([]any)[0].(map[string]any)
	tls, ok := entry["tlsConfig"].(map[string]any)
	if !ok {
		t.Fatalf("remoteWrite entry has no tlsConfig: %v", entry)
	}
	ca, ok := tls["ca"].(map[string]any)
	if !ok {
		t.Fatalf("tlsConfig has no ca reference: %v", tls)
	}
	secret, ok := ca["secret"].(map[string]any)
	if !ok {
		t.Fatalf("tlsConfig.ca is not a secret reference: %v", ca)
	}
	if secret["name"] != "osac-observability-uwm-ca" || secret["key"] != "ca.crt" {
		t.Fatalf("tlsConfig.ca secret = %v, want osac-observability-uwm-ca/ca.crt", secret)
	}
}

func TestMergeUserWorkloadPreservesUnrelatedKeys(t *testing.T) {
	current := []byte(`prometheus:
  retention: 24h
alertmanager: {}
`)
	out, err := MergeUserWorkload(current, testUWMOptions(true))
	if err != nil {
		t.Fatalf("MergeUserWorkload: %v", err)
	}
	doc := parseDocument(t, out)
	if _, ok := doc["alertmanager"]; !ok {
		t.Fatalf("alertmanager was dropped:\n%s", out)
	}
	prom := prometheusUWM(t, out)
	if prom["retention"] != "24h" {
		t.Fatalf("retention changed to %v", prom["retention"])
	}
	labels := prom["externalLabels"].(map[string]any)
	if labels["osac_cluster"] != "management" || labels["managed_by"] != "osac" {
		t.Fatalf("external labels = %v", labels)
	}
}

func TestMergeUserWorkloadRejectsADifferentNameForTheReceiveURL(t *testing.T) {
	current := []byte(`prometheus:
  remoteWrite:
    - name: guest
      url: ` + testReceiveURL + `
`)
	out, err := MergeUserWorkload(current, testUWMOptions(true))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), `remoteWrite entry "guest" already targets the OSAC Thanos Receive URL`) {
		t.Fatalf("error text %q lacks the fixed message", err.Error())
	}
	if string(out) != string(current) {
		t.Fatalf("conflict changed the document:\n%s", out)
	}
}

func TestMergeUserWorkloadReplacesAStaleOSACEntry(t *testing.T) {
	current := []byte(`prometheus:
  remoteWrite:
    - name: osac
      url: https://old.example.com/api/v1/receive
    - name: guest
      url: https://guest.example.com/api/v1/receive
`)
	out, err := MergeUserWorkload(current, testUWMOptions(true))
	if err != nil {
		t.Fatalf("MergeUserWorkload: %v", err)
	}
	prom := prometheusUWM(t, out)
	entries := prom["remoteWrite"].([]any)
	if len(entries) != 2 {
		t.Fatalf("remoteWrite has %d entries, want 2:\n%s", len(entries), out)
	}
	first := entries[0].(map[string]any)
	if first["name"] != "osac" || first["url"] != testReceiveURL {
		t.Fatalf("osac entry = %v", first)
	}
	second := entries[1].(map[string]any)
	if second["name"] != "guest" || second["url"] != "https://guest.example.com/api/v1/receive" {
		t.Fatalf("guest entry = %v", second)
	}
}

func TestMergeUserWorkloadIsIdempotent(t *testing.T) {
	first, err := MergeUserWorkload(nil, testUWMOptions(true))
	if err != nil {
		t.Fatalf("first MergeUserWorkload: %v", err)
	}
	second, err := MergeUserWorkload(first, testUWMOptions(true))
	if err != nil {
		t.Fatalf("second MergeUserWorkload: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("second merge changed the document:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestMergeUserWorkloadDisabledRemovesOnlyOwnedKeys(t *testing.T) {
	current := []byte(`prometheus:
  retention: 24h
  externalLabels:
    osac_cluster: management
    managed_by: osac
    region: us-east-1
  remoteWrite:
    - name: osac
      url: ` + testReceiveURL + `
    - name: guest
      url: https://guest.example.com/api/v1/receive
alertmanager: {}
`)
	out, err := MergeUserWorkload(current, testUWMOptions(false))
	if err != nil {
		t.Fatalf("MergeUserWorkload: %v", err)
	}
	want := parseDocument(t, []byte(`prometheus:
  retention: 24h
  externalLabels:
    region: us-east-1
  remoteWrite:
    - name: guest
      url: https://guest.example.com/api/v1/receive
alertmanager: {}
`))
	got := parseDocument(t, out)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("disabled document mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestMergeUserWorkloadDisabledWithoutAConfigMapIsANoOp(t *testing.T) {
	out, err := MergeUserWorkload(nil, testUWMOptions(false))
	if err != nil {
		t.Fatalf("MergeUserWorkload: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty output, got:\n%s", out)
	}
}

func TestMergeEnablesUserWorkloadAtTheTopLevel(t *testing.T) {
	out, err := Merge([]byte("prometheusK8s:\n  retention: 15d\n"), testOptions(true))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	doc := parseDocument(t, out)
	if doc["enableUserWorkload"] != true {
		t.Fatalf("enableUserWorkload = %v, want true:\n%s", doc["enableUserWorkload"], out)
	}
	if _, ok := prometheusK8s(t, out)["enableUserWorkload"]; ok {
		t.Fatalf("enableUserWorkload was written under prometheusK8s:\n%s", out)
	}
}

func TestMergeDisabledKeepsUserWorkloadEnabled(t *testing.T) {
	current := []byte(`enableUserWorkload: true
prometheusK8s:
  remoteWrite:
    - name: osac
      url: https://old.example.com/api/v1/receive
`)
	out, err := Merge(current, testOptions(false))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	doc := parseDocument(t, out)
	if doc["enableUserWorkload"] != true {
		t.Fatalf("disable removed enableUserWorkload:\n%s", out)
	}
}
