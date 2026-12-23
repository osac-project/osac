package remotewrite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	testReceiveURL = "https://thanos-receive.osac-observability.svc.cluster.local:19291/api/v1/receive"
	testNamespace  = "(osac|osac-csi|osac-observability)"
)

func TestCutoverRejectsAmbiguousLookup(t *testing.T) {
	for _, data := range []string{
		"p: &p {remoteWrite: [{name: osac, url: old}]}\nprometheusK8s: *p",
		"prometheusK8s: {<<: {remoteWrite: [{name: osac, url: old}]}}",
		"prometheusK8s: {remoteWrite: [{<<: {name: osac}, url: old}]}",
		"prometheusK8s: {remoteWrite: [{name: other, name: osac, url: old}]}",
		"prometheusK8s: {remoteWrite: [], remoteWrite: [{name: osac, url: old}]}",
		"prometheusK8s: {}\nprometheusK8s: {remoteWrite: [{name: osac, url: old}]}",
		"writer: &name osac\nprometheusK8s: {remoteWrite: [{name: *name, url: old}]}",
	} {
		if out, err := RemoveWriter([]byte(data), "prometheusK8s", "old"); err == nil || string(out) != data {
			t.Errorf("accepted ambiguous writer: %s", data)
		}
	}
}

func TestCutoverProtectsSharedAnchor(t *testing.T) {
	assertSharedAnchorProtected(t, `prometheusK8s:
  &rw remoteWrite:
    - {name: osac, url: old}
  externalLabels: {label: *rw}
`)
	data := `prometheusK8s:
  remoteWrite:
    - name: osac
      url: old
      tlsConfig: &shared {serverName: monitoring}
    - name: team
      url: other
      tlsConfig: *shared
`
	assertSharedAnchorProtected(t, data)
}

func assertSharedAnchorProtected(t *testing.T, data string) {
	t.Helper()
	out, err := RemoveWriter([]byte(data), "prometheusK8s", "old")
	if err == nil || !strings.Contains(err.Error(), "anchor") || string(out) != data {
		t.Fatalf("expected unchanged input and anchor conflict, got %s, %v", out, err)
	}
	var parsed map[string]any
	if err := yaml.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
}

func TestCutoverRejectsUnexpectedDestination(t *testing.T) {
	data := "prometheusK8s: {remoteWrite: [{name: osac, url: https://other}]}"
	if out, err := RemoveWriter([]byte(data), "prometheusK8s", testReceiveURL); err == nil || string(out) != data {
		t.Fatalf("expected unchanged input and conflict, got %s, %v", out, err)
	}
}

func testOptions(enabled bool) Options {
	return Options{
		Enabled:            enabled,
		EnableUserWorkload: enabled,
		ReceiveURL:         testReceiveURL,
		PlatformNamespaces: []string{"osac", "osac-csi", "osac-observability"},
		ProviderMetrics:    []string{"osac_metering_.*"},
	}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

// parseDocument decodes YAML into the generic tree the assertions compare, so
// map key order never matters but list order always does.
func parseDocument(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse document: %v\n%s", err, data)
	}
	return doc
}

func prometheusK8s(t *testing.T, data []byte) map[string]any {
	t.Helper()
	doc := parseDocument(t, data)
	prom, ok := doc["prometheusK8s"].(map[string]any)
	if !ok {
		t.Fatalf("no prometheusK8s block in:\n%s", data)
	}
	return prom
}

// expectedPayload is the first-stage allow-all payload: only the
// prometheus_replica labeldrop, the visibility stamping, and any configured
// drop list. The keep/drop machinery is absent because no families are
// configured.
func expectedPayload() map[string]any {
	raw := fmt.Sprintf(`enableUserWorkload: true
prometheusK8s:
  externalLabels:
    osac_cluster: management
    managed_by: osac
  remoteWrite:
    - name: osac
      url: %s
      tlsConfig:
        ca:
          configMap:
            name: serving-certs-ca-bundle
            key: service-ca.crt
      writeRelabelConfigs:
        - action: labeldrop
          regex: prometheus_replica
        - action: replace
          targetLabel: visibility
          replacement: platform
        - action: replace
          sourceLabels: [__name__]
          targetLabel: visibility
          regex: (osac_metering_.*)
          replacement: provider
`, testReceiveURL)
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		panic(err)
	}
	return doc
}

// TestMergeKeepFamiliesRestoresTheAllowlist pins that configuring
// KeepMetricFamilies restores the stamp-and-drop allowlist, so a deployment
// can restrict collection through values alone.
func TestMergeKeepFamiliesRestoresTheAllowlist(t *testing.T) {
	opts := testOptions(true)
	opts.KeepMetricFamilies = []string{"kube_.*", "osac_.*"}
	opts.DropMetricFamilies = []string{"kserve_.*"}
	out, err := Merge(nil, opts)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	prom := prometheusK8s(t, out)
	entry := remoteWriteEntryByName(t, prom)
	rules := entry["writeRelabelConfigs"].([]any)
	var actions []string
	for _, r := range rules {
		actions = append(actions, fmt.Sprint(r.(map[string]any)["action"]))
	}
	// labeldrop, stamp, drop-unkept, labeldrop, drop, then two visibility rules.
	if len(rules) != 7 {
		t.Fatalf("expected 7 relabel rules with configured families, got %d: %v", len(rules), rules)
	}
	kept, _ := rules[1].(map[string]any)["regex"].(string)
	if kept != "kube_.*|osac_.*" {
		t.Fatalf("keep regex = %q, want the configured families joined", kept)
	}
	dropped, _ := rules[4].(map[string]any)["regex"].(string)
	if dropped != "(kserve_.*)" {
		t.Fatalf("drop regex = %q, want the configured drop families", dropped)
	}
}

func remoteWriteEntryByName(t *testing.T, prom map[string]any) map[string]any {
	t.Helper()
	entries, ok := prom["remoteWrite"].([]any)
	if !ok {
		t.Fatalf("no remoteWrite entries in %v", prom)
	}
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		if entry["name"] == "osac" {
			return entry
		}
	}
	t.Fatalf("no osac remoteWrite entry in %v", prom)
	return nil
}

func TestMergeEmptyEnabledWritesTheFullPayload(t *testing.T) {
	out, err := Merge(nil, testOptions(true))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	got := parseDocument(t, out)
	want := expectedPayload()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

// TestMergeEnabledAvoidsReservedExternalLabels pins that the enable path stays
// clear of the external-label keys the OpenShift monitoring ConfigMap webhook
// reserves. A document that sets any of them is refused outright -- the webhook
// denies the whole ConfigMap update -- so the management remote write never
// installs. The cluster label OSAC wants instead uses its own prefixed key.
func TestMergeEnabledAvoidsReservedExternalLabels(t *testing.T) {
	out, err := Merge(nil, testOptions(true))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	labels := prometheusK8s(t, out)["externalLabels"].(map[string]any)
	for _, reserved := range []string{"prometheus", "prometheus_replica", "cluster"} {
		if _, ok := labels[reserved]; ok {
			t.Fatalf("externalLabels sets reserved key %q: %v", reserved, labels)
		}
	}
	if labels["osac_cluster"] != "management" {
		t.Fatalf("externalLabels = %v, want osac_cluster: management", labels)
	}
}

// TestMergeEnabledTrustsTheServiceCAThroughAConfigMapReference pins the TLS
// shape the OpenShift monitoring webhook accepts. It rejects unknown fields,
// so the upstream Prometheus `caFile` spelling fails the whole ConfigMap
// update instead of taking effect. The CA must be named by SecretOrConfigMap
// reference; Prometheus already mounts serving-certs-ca-bundle from the
// service CA, so the operator reuses that mount for Thanos Receive.
func TestMergeEnabledTrustsTheServiceCAThroughAConfigMapReference(t *testing.T) {
	out, err := Merge(nil, testOptions(true))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	entry := prometheusK8s(t, out)["remoteWrite"].([]any)[0].(map[string]any)
	tls, ok := entry["tlsConfig"].(map[string]any)
	if !ok {
		t.Fatalf("remoteWrite entry has no tlsConfig: %v", entry)
	}
	if _, ok := tls["caFile"]; ok {
		t.Fatalf("tlsConfig uses the rejected caFile field: %v", tls)
	}
	ca, ok := tls["ca"].(map[string]any)
	if !ok {
		t.Fatalf("tlsConfig has no ca reference: %v", tls)
	}
	cm, ok := ca["configMap"].(map[string]any)
	if !ok {
		t.Fatalf("tlsConfig.ca is not a configMap reference: %v", ca)
	}
	if cm["name"] != "serving-certs-ca-bundle" || cm["key"] != "service-ca.crt" {
		t.Fatalf("tlsConfig.ca configMap = %v, want serving-certs-ca-bundle/service-ca.crt", cm)
	}
}

func TestMergePreservesUnrelatedKeys(t *testing.T) {
	out, err := Merge(readFixture(t, "unrelated.yaml"), testOptions(true))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	doc := parseDocument(t, out)
	if _, ok := doc["alertmanagerMain"]; !ok {
		t.Fatalf("alertmanagerMain was dropped:\n%s", out)
	}
	prom := prometheusK8s(t, out)
	if prom["retention"] != "15d" {
		t.Fatalf("retention changed to %v", prom["retention"])
	}
	if value, ok := prom["scrapeInterval"]; ok {
		t.Fatalf("scrapeInterval was written: %v", value)
	}
	labels := prom["externalLabels"].(map[string]any)
	if labels["osac_cluster"] != "management" || labels["managed_by"] != "osac" {
		t.Fatalf("external labels = %v", labels)
	}
}

func TestMergeKeepsUserWorkloadEnabledAtTheTopLevel(t *testing.T) {
	out, err := Merge(readFixture(t, "user-workload.yaml"), testOptions(true))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	doc := parseDocument(t, out)
	if doc["enableUserWorkload"] != true {
		t.Fatalf("enableUserWorkload was not preserved:\n%s", out)
	}
	prom := prometheusK8s(t, out)
	if _, ok := prom["enableUserWorkload"]; ok {
		t.Fatalf("enableUserWorkload was written under prometheusK8s:\n%s", out)
	}
	if _, ok := prom["userWorkloadMonitoring"]; ok {
		t.Fatalf("userWorkloadMonitoring was written:\n%s", out)
	}
}

func TestMergeRejectsADifferentNameForTheReceiveURL(t *testing.T) {
	current := readFixture(t, "conflict.yaml")
	out, err := Merge(current, testOptions(true))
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

func TestMergeReplacesAStaleOSACEntry(t *testing.T) {
	out, err := Merge(readFixture(t, "stale-osac.yaml"), testOptions(true))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	prom := prometheusK8s(t, out)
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

func TestMergeIsIdempotent(t *testing.T) {
	first, err := Merge(readFixture(t, "unrelated.yaml"), testOptions(true))
	if err != nil {
		t.Fatalf("first Merge: %v", err)
	}
	second, err := Merge(first, testOptions(true))
	if err != nil {
		t.Fatalf("second Merge: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("second merge changed the document:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestMergeDisabledRemovesOnlyOwnedKeys(t *testing.T) {
	out, err := Merge(readFixture(t, "disabled.yaml"), testOptions(false))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	want := parseDocument(t, []byte(`enableUserWorkload: true
prometheusK8s:
  retention: 15d
  scrapeInterval: 1m
  externalLabels:
    region: us-east-1
  remoteWrite:
    - name: guest
      url: https://guest.example.com/api/v1/receive
alertmanagerMain: {}
`))
	got := parseDocument(t, out)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("disabled document mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

// TestMergeDisabledKeepsLabelsOSACDoesNotOwn pins that the disable path only
// removes the label values OSAC wrote. A cluster whose external labels already
// name another cluster or owner must keep them even though the same key names
// appear.
func TestMergeDisabledKeepsLabelsOSACDoesNotOwn(t *testing.T) {
	out, err := Merge(readFixture(t, "foreign-labels.yaml"), testOptions(false))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	want := parseDocument(t, []byte(`prometheusK8s:
  retention: 15d
  scrapeInterval: 1m
  externalLabels:
    osac_cluster: prod-east
    managed_by: platform-team
    region: us-east-1
  remoteWrite:
    - name: guest
      url: https://guest.example.com/api/v1/receive
`))
	got := parseDocument(t, out)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("disabled document mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

// TestMergeDisabledLeavesForeignLabelsWhenNothingElseIsOwned proves the label
// removal is value gated on its own: there is no osac entry whose removal could
// mask a changed document.
func TestMergeDisabledLeavesForeignLabelsWhenNothingElseIsOwned(t *testing.T) {
	current := []byte(`prometheusK8s:
  externalLabels:
    osac_cluster: prod-east
    managed_by: platform-team
`)
	out, err := Merge(current, testOptions(false))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if string(out) != string(current) {
		t.Fatalf("document changed:\n%s", out)
	}
}

// TestMergeLeavesTheScrapeIntervalAlone pins that neither direction touches
// prometheusK8s.scrapeInterval. The OpenShift monitoring webhook rejects that
// field as unknown, so writing it fails the whole ConfigMap update, and the
// platform Prometheus already scrapes every 30s of its own accord.
func TestMergeLeavesTheScrapeIntervalAlone(t *testing.T) {
	current := []byte(`prometheusK8s:
  scrapeInterval: 15s
`)
	enabled, err := Merge(current, testOptions(true))
	if err != nil {
		t.Fatalf("Merge enabled: %v", err)
	}
	if got := prometheusK8s(t, enabled)["scrapeInterval"]; got != "15s" {
		t.Fatalf("enable changed scrapeInterval to %v", got)
	}
	disabled, err := Merge(enabled, testOptions(false))
	if err != nil {
		t.Fatalf("Merge disabled: %v", err)
	}
	want := parseDocument(t, []byte(`enableUserWorkload: true
prometheusK8s:
  scrapeInterval: 15s
`))
	if got := parseDocument(t, disabled); !reflect.DeepEqual(got, want) {
		t.Fatalf("disable left a different document\n got: %#v\nwant: %#v", got, want)
	}
}

func TestMergeDisabledWithoutAConfigMapIsANoOp(t *testing.T) {
	out, err := Merge(nil, testOptions(false))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty output, got:\n%s", out)
	}
}

func TestMergeDisabledWithoutOwnedKeysLeavesTheDocumentAlone(t *testing.T) {
	current := readFixture(t, "unrelated.yaml")
	out, err := Merge(current, testOptions(false))
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if string(out) != string(current) {
		t.Fatalf("document changed:\n%s", out)
	}
}
