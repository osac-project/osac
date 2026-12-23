// Package remotewrite merges the keys OSAC owns into the management cluster's
// monitoring ConfigMaps. Merge handles cluster-monitoring-config: it keeps the
// platform Prometheus remote-write for infrastructure metrics and enables user
// workload monitoring. MergeUserWorkload handles user-workload-monitoring-config:
// it adds the remote-write for the OSAC control-plane Series that UWM scrapes.
// Both preserve every key they do not own, including scrapeInterval: the
// OpenShift monitoring webhook rejects that field as unknown, and each
// Prometheus already scrapes on its own interval.
package remotewrite

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrConflict reports a differently named remoteWrite entry that already
// targets the OSAC Thanos Receive URL. Merge returns the input unchanged.
var ErrConflict = errors.New("remoteWrite entry already targets the OSAC Thanos Receive URL")

// The service CA bundle the OpenShift monitoring stack injects into
// openshift-monitoring. Prometheus mounts it at
// /etc/prometheus/configmaps/serving-certs-ca-bundle, and it signs the
// service-serving certificates Thanos Receive presents.
const (
	caConfigMap    = "serving-certs-ca-bundle"
	caConfigMapKey = "service-ca.crt"
)

// Options carries the values the management cluster writes with.
type Options struct {
	Enabled bool
	// EnableUserWorkload sets the top-level enableUserWorkload flag in
	// cluster-monitoring-config. The disable path never clears it: UWM is a
	// cluster-wide feature other users can rely on.
	EnableUserWorkload bool
	ReceiveURL         string
	PlatformNamespaces []string
	// ProviderMetrics lists the metric families that only a Cloud Provider
	// Admin may read. Every stored series is stamped with a `visibility` label
	// from this list, and the admin query gate enforces it.
	ProviderMetrics []string
	// KeepMetricFamilies restricts the store to the listed metric families.
	// The first stage keeps every scraped series: an empty list means
	// allow-all, and per-family rules return as values once the collection
	// policy is decided.
	KeepMetricFamilies []string
	// DropMetricFamilies lists families dropped even when allow-all is in
	// effect. An empty list drops nothing.
	DropMetricFamilies []string
	// UWMRemoteWriteCASecret names the Secret in
	// openshift-user-workload-monitoring that carries the service CA for the
	// UWM remote-write connection. UWM resolves remote-write TLS references in
	// its own namespace, not in openshift-monitoring.
	UWMRemoteWriteCASecret string
	UWMRemoteWriteCAKey    string
}

// Merge returns the cluster-monitoring-config document with OSAC's owned keys
// upserted, or with only those keys removed when Enable is false. An empty
// current document is a no-op when disabled and the full payload when enabled.
func Merge(current []byte, opts Options) ([]byte, error) {
	doc, err := decode(current)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		if !opts.Enabled {
			return current, nil
		}
		doc = documentOf(mappingOf())
	}

	root := doc.Content[0]
	if opts.Enabled {
		if err := upsertEnabled(root, opts); err != nil {
			return current, err
		}
	} else if !removeOwned(root, opts) {
		return current, nil
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshal cluster-monitoring-config: %w", err)
	}
	return out, nil
}

// MergeUserWorkload returns the user-workload-monitoring-config document with
// OSAC's remote-write entry and external labels upserted, or with only those
// keys removed when Enabled is false. An empty current document is a no-op
// when disabled and the full payload when enabled.
func MergeUserWorkload(current []byte, opts Options) ([]byte, error) {
	if opts.Enabled && (opts.UWMRemoteWriteCASecret == "" || opts.UWMRemoteWriteCAKey == "") {
		return nil, errors.New("user-workload remote-write CA secret and key are required")
	}
	doc, err := decode(current)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		if !opts.Enabled {
			return current, nil
		}
		doc = documentOf(mappingOf())
	}

	root := doc.Content[0]
	if opts.Enabled {
		if err := upsertUserWorkload(root, opts); err != nil {
			return current, err
		}
	} else if !removeUserWorkloadOwned(root) {
		return current, nil
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshal user-workload-monitoring-config: %w", err)
	}
	return out, nil
}

// RemoveWriter retires only a confirmed standalone destination. Unlike disable,
// cutover leaves external labels and trust material available for rollback.
func RemoveWriter(current []byte, section, priorURL string) ([]byte, error) {
	doc, err := decode(current)
	if err != nil || doc == nil {
		return current, err
	}
	root := doc.Content[0]
	if !directMapping(root) {
		return current, errors.New("ambiguous monitoring configuration")
	}
	prom := mappingValue(root, section)
	if prom == nil {
		return current, nil
	}
	if !directMapping(prom) {
		return current, fmt.Errorf("ambiguous %s configuration", section)
	}
	entries := mappingValue(prom, "remoteWrite")
	if entries == nil {
		return current, nil
	}
	if entries.Kind != yaml.SequenceNode {
		return current, fmt.Errorf("%s.remoteWrite is not a sequence", section)
	}
	index := -1
	for i, entry := range entries.Content {
		if !directMapping(entry) || !directString(entry, "name") || !directString(entry, "url") {
			return current, fmt.Errorf("%s.remoteWrite[%d]: ambiguous writer", section, i)
		}
		if scalarValue(entry, "name") != "osac" {
			continue
		}
		if index >= 0 || priorURL == "" || scalarValue(entry, "url") != priorURL {
			return current, fmt.Errorf("%s.remoteWrite: ambiguous osac writer or unexpected destination", section)
		}
		index = i
	}
	if index < 0 {
		return current, nil
	}
	removed := entries.Content[index]
	var removedKey *yaml.Node
	if len(entries.Content) == 1 {
		removed = entries
		for i := 1; i < len(prom.Content); i += 2 {
			if prom.Content[i] == entries {
				removedKey = prom.Content[i-1]
				break
			}
		}
	}
	if referencesRemovedAnchor(doc, removed, removedKey) {
		return current, fmt.Errorf("%s.remoteWrite: resolve shared YAML anchor references before removing the osac writer", section)
	}
	if len(entries.Content) == 1 {
		deleteKey(prom, "remoteWrite")
	} else {
		entries.Content = append(entries.Content[:index], entries.Content[index+1:]...)
	}
	return yaml.Marshal(doc)
}

// A first-key lookup is authoritative only for plain, unique keys. Reject
// merges and aliases on the lookup path, not anchors in unrelated settings.
func directMapping(node *yaml.Node) bool {
	if node.Kind != yaml.MappingNode {
		return false
	}
	keys := make(map[string]bool, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || keys[key.Value] {
			return false
		}
		keys[key.Value] = true
	}
	return true
}

func directString(mapping *yaml.Node, key string) bool {
	value := mappingValue(mapping, key)
	return value == nil || (value.Kind == yaml.ScalarNode && value.ShortTag() == "!!str")
}

// Follow Content only: Alias edges can be cyclic and are not emitted inline.
func referencesRemovedAnchor(node, removed, removedKey *yaml.Node) bool {
	if node == removed || node == removedKey {
		return false
	}
	if node.Alias != nil && (node.Alias == removedKey || containsNode(removed, node.Alias)) {
		return true
	}
	for _, child := range node.Content {
		if referencesRemovedAnchor(child, removed, removedKey) {
			return true
		}
	}
	return false
}

func containsNode(root, target *yaml.Node) bool {
	if root == target {
		return true
	}
	for _, child := range root.Content {
		if containsNode(child, target) {
			return true
		}
	}
	return false
}

func decode(current []byte) (*yaml.Node, error) {
	if len(bytes.TrimSpace(current)) == 0 {
		return nil, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(current, &doc); err != nil {
		return nil, fmt.Errorf("parse cluster-monitoring-config: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, errors.New("cluster-monitoring-config is not a YAML document")
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("cluster-monitoring-config is not a mapping")
	}
	return &doc, nil
}

func upsertEnabled(root *yaml.Node, opts Options) error {
	prom := ensureMapping(root, "prometheusK8s")

	// OpenShift's monitoring ConfigMap admission webhook reserves the
	// external-label keys prometheus, prometheus_replica and cluster, and it
	// denies the whole ConfigMap update when any of them is set here. The
	// cluster label therefore carries an OSAC-owned prefix instead.
	setOSACLabels(prom)
	if err := upsertRemoteWrite(prom, opts, remoteWriteEntry(opts)); err != nil {
		return err
	}
	if opts.EnableUserWorkload {
		setBool(root, "enableUserWorkload", true)
	}
	return nil
}

func upsertUserWorkload(root *yaml.Node, opts Options) error {
	prom := ensureMapping(root, "prometheus")
	setOSACLabels(prom)
	return upsertRemoteWrite(prom, opts, userWorkloadRemoteWriteEntry(opts))
}

func setOSACLabels(parent *yaml.Node) {
	labels := ensureMapping(parent, "externalLabels")
	setScalar(labels, "osac_cluster", "management")
	setScalar(labels, "managed_by", "osac")
}

func upsertRemoteWrite(parent *yaml.Node, opts Options, replacement *yaml.Node) error {
	entries := ensureSequence(parent, "remoteWrite")
	osacIndex := -1
	for i, entry := range entries.Content {
		name := scalarValue(entry, "name")
		if name == "osac" {
			if osacIndex < 0 {
				osacIndex = i
			}
			continue
		}
		if scalarValue(entry, "url") == opts.ReceiveURL {
			return fmt.Errorf("%w: remoteWrite entry %q already targets the OSAC Thanos Receive URL", ErrConflict, name)
		}
	}

	if osacIndex >= 0 {
		entries.Content[osacIndex] = replacement
		entries.Content = dropDuplicateOSAC(entries.Content, osacIndex)
	} else {
		entries.Content = append(entries.Content, replacement)
	}
	return nil
}

func dropDuplicateOSAC(entries []*yaml.Node, keep int) []*yaml.Node {
	kept := entries[:0]
	for i, entry := range entries {
		if i != keep && scalarValue(entry, "name") == "osac" {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func removeOwned(root *yaml.Node, _ Options) bool {
	return removeRemoteWriteAndLabels(mappingValue(root, "prometheusK8s"))
}

func removeUserWorkloadOwned(root *yaml.Node) bool {
	return removeRemoteWriteAndLabels(mappingValue(root, "prometheus"))
}

func removeRemoteWriteAndLabels(prom *yaml.Node) bool {
	if prom == nil || prom.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	if labels := mappingValue(prom, "externalLabels"); labels != nil && labels.Kind == yaml.MappingNode {
		changed = deleteKeyWithValue(labels, "osac_cluster", "management") || changed
		changed = deleteKeyWithValue(labels, "managed_by", "osac") || changed
		if len(labels.Content) == 0 {
			changed = deleteKey(prom, "externalLabels") || changed
		}
	}
	if entries := mappingValue(prom, "remoteWrite"); entries != nil && entries.Kind == yaml.SequenceNode {
		kept := entries.Content[:0]
		for _, entry := range entries.Content {
			if scalarValue(entry, "name") == "osac" {
				changed = true
				continue
			}
			kept = append(kept, entry)
		}
		entries.Content = kept
		if len(entries.Content) == 0 {
			_ = deleteKey(prom, "remoteWrite")
		}
	}
	return changed
}

func remoteWriteEntry(opts Options) *yaml.Node {
	return mappingOf(
		key("name"), scalar("osac"),
		key("url"), scalar(opts.ReceiveURL),
		// The monitoring webhook rejects unknown fields, so the upstream
		// Prometheus caFile spelling fails the whole ConfigMap update. Name
		// the service CA by reference instead: Prometheus already mounts
		// serving-certs-ca-bundle at
		// /etc/prometheus/configmaps/serving-certs-ca-bundle, which is the
		// signer of the Thanos Receive serving certificate.
		key("tlsConfig"), mappingOf(
			key("ca"), mappingOf(
				key("configMap"), mappingOf(
					key("name"), scalar(caConfigMap),
					key("key"), scalar(caConfigMapKey),
				),
			),
		),
		key("writeRelabelConfigs"), relabelConfigs(opts),
	)
}

func userWorkloadRemoteWriteEntry(opts Options) *yaml.Node {
	return mappingOf(
		key("name"), scalar("osac"),
		key("url"), scalar(opts.ReceiveURL),
		// UWM resolves remote-write TLS references in its own namespace. The
		// installer copies the service CA into a Secret there; the platform
		// ConfigMap in openshift-monitoring is not reachable from UWM.
		key("tlsConfig"), mappingOf(
			key("ca"), mappingOf(
				key("secret"), mappingOf(
					key("name"), scalar(opts.UWMRemoteWriteCASecret),
					key("key"), scalar(opts.UWMRemoteWriteCAKey),
				),
			),
		),
		key("writeRelabelConfigs"), uwmRelabelConfigs(opts),
	)
}

// uwmRelabelConfigs adds the namespace catch-all the platform entry does not
// need: platform Prometheus only scraped namespaces labeled for cluster
// monitoring, while UWM resolves every ServiceMonitor in the cluster. Drop any
// series that carries a namespace outside the OSAC namespaces so another
// workload's metrics cannot enter the OSAC store; series without a namespace
// (node and cluster level) stay.
func uwmRelabelConfigs(opts Options) *yaml.Node {
	rules := relabelConfigs(opts)
	platform := fmt.Sprintf("(%s)", strings.Join(opts.PlatformNamespaces, "|"))
	rules.Content = append(rules.Content,
		mappingOf(
			key("action"), scalar("replace"),
			key("sourceLabels"), sequenceOf(scalar("namespace")),
			key("targetLabel"), scalar("__tmp_osac_ns"),
			key("regex"), scalar(platform),
			key("replacement"), scalar("keep"),
		),
		mappingOf(
			key("action"), scalar("drop"),
			key("sourceLabels"), sequenceOf(scalar("namespace"), scalar("__tmp_osac_ns")),
			key("separator"), scalar(";"),
			key("regex"), scalar(".+;"),
		),
		mappingOf(
			key("action"), scalar("labeldrop"),
			key("regex"), scalar("__tmp_osac_ns"),
		),
	)
	return rules
}

// relabelConfigs stamps the visibility label and applies the collection
// policy. The first stage keeps every scraped series: an empty
// KeepMetricFamilies means allow-all, and DropMetricFamilies lists the only
// families dropped in that mode. The stamp-and-drop machinery stays so a
// deployment that later wants a strict allowlist configures values rather
// than waiting for code.
func relabelConfigs(opts Options) *yaml.Node {
	rules := sequenceOf(
		mappingOf(
			key("action"), scalar("labeldrop"),
			key("regex"), scalar("prometheus_replica"),
		),
	)
	if len(opts.KeepMetricFamilies) > 0 {
		rules.Content = append(rules.Content,
			mappingOf(
				key("action"), scalar("replace"),
				key("sourceLabels"), sequenceOf(scalar("__name__")),
				key("targetLabel"), scalar("__tmp_keep"),
				key("regex"), scalar(strings.Join(opts.KeepMetricFamilies, "|")),
				key("replacement"), scalar("keep"),
			),
			dropNothingKept(".*;"),
			labeldropKeep(),
		)
	}
	if drop := dropRegex(opts.DropMetricFamilies); drop != "" {
		rules.Content = append(rules.Content,
			mappingOf(
				key("action"), scalar("drop"),
				key("sourceLabels"), sequenceOf(scalar("__name__")),
				key("regex"), scalar(drop),
			),
		)
	}
	// Metric visibility. Every stored series carries it, so the query gate
	// can restrict a persona to one class without parsing metric names:
	// platform first for everything, then the provider families override.
	// The rules are ordered, and the second matches only series the first
	// has already stamped.
	rules.Content = append(rules.Content,
		mappingOf(
			key("action"), scalar("replace"),
			key("targetLabel"), scalar("visibility"),
			key("replacement"), scalar("platform"),
		),
		mappingOf(
			key("action"), scalar("replace"),
			key("sourceLabels"), sequenceOf(scalar("__name__")),
			key("targetLabel"), scalar("visibility"),
			key("regex"), scalar(providerRegex(opts.ProviderMetrics)),
			key("replacement"), scalar("provider"),
		),
	)
	return rules
}

// dropRegex joins the configured drop families into one anchored
// alternation. An empty list drops nothing.
func dropRegex(metrics []string) string {
	if len(metrics) == 0 {
		return ""
	}
	return "(" + strings.Join(metrics, "|") + ")"
}

// providerRegex joins the configured provider-only metric families into one
// anchored alternation. An empty list classifies everything as platform, which
// keeps the gate's scope matcher harmless when no split is configured.
func providerRegex(metrics []string) string {
	if len(metrics) == 0 {
		return "^$"
	}
	return "(" + strings.Join(metrics, "|") + ")"
}

func dropNothingKept(regex string) *yaml.Node {
	return mappingOf(
		key("action"), scalar("drop"),
		key("sourceLabels"), sequenceOf(scalar("__name__"), scalar("__tmp_keep")),
		key("separator"), scalar(";"),
		key("regex"), scalar(regex),
	)
}

func labeldropKeep() *yaml.Node {
	return mappingOf(
		key("action"), scalar("labeldrop"),
		key("regex"), scalar("__tmp_keep"),
	)
}

func documentOf(root *yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}
}

func key(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func scalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func mappingOf(pairs ...*yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: pairs}
}

func sequenceOf(items ...*yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: items}
}

func mappingValue(mapping *yaml.Node, name string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func scalarValue(mapping *yaml.Node, name string) string {
	value := mappingValue(mapping, name)
	if value == nil || value.Kind != yaml.ScalarNode {
		return ""
	}
	return value.Value
}

// ensureMapping returns the mapping under name, replacing a null or missing
// value and leaving any other scalar to be reported by the caller's reads.
func ensureMapping(mapping *yaml.Node, name string) *yaml.Node {
	if value := mappingValue(mapping, name); value != nil && value.Kind == yaml.MappingNode {
		return value
	}
	replacement := mappingOf()
	setNode(mapping, name, replacement)
	return replacement
}

func ensureSequence(mapping *yaml.Node, name string) *yaml.Node {
	if value := mappingValue(mapping, name); value != nil && value.Kind == yaml.SequenceNode {
		return value
	}
	replacement := sequenceOf()
	setNode(mapping, name, replacement)
	return replacement
}

func setScalar(mapping *yaml.Node, name, value string) {
	setNode(mapping, name, scalar(value))
}

func setBool(mapping *yaml.Node, name string, value bool) {
	setNode(mapping, name, &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!bool",
		Value: strconv.FormatBool(value),
	})
}

func setNode(mapping *yaml.Node, name string, value *yaml.Node) {
	if mappingValue(mapping, name) != nil {
		for i := 0; i+1 < len(mapping.Content); i += 2 {
			if mapping.Content[i].Value == name {
				mapping.Content[i+1] = value
				return
			}
		}
	}
	mapping.Content = append(mapping.Content, key(name), value)
}

func deleteKey(mapping *yaml.Node, name string) bool {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
			return true
		}
	}
	return false
}

// deleteKeyWithValue removes a key only when it still carries the value OSAC
// wrote. The disable path must not strip a label another operator set to a
// different value under the same key.
func deleteKeyWithValue(mapping *yaml.Node, name, value string) bool {
	if scalarValue(mapping, name) != value {
		return false
	}
	return deleteKey(mapping, name)
}
