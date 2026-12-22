// Copyright 2026 Red Hat Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
// compliance with the License. You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software distributed under the License is
// distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or
// implied. See the License for the specific language governing permissions and limitations under the
// License.

// Package stamper stamps tenant attribution labels onto the management
// cluster's remote-write series before they reach Thanos Receive. It sits
// between the platform Prometheus and Receive: the write is already
// in-cluster and authenticated by the ServiceAccount network policy, so no
// client verification happens here. The inventory store supplies the mapping
// from series labels to organization and project; a series no snapshot
// attributes is forwarded unstamped, because the platform series OSAC itself
// scrapes carry no tenant identity.
package stamper

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/golang/snappy"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/osac-project/osac/osac-observability/internal/inventory"
)

// Labels stamped on every attributed series.
const (
	TenantLabel  = "osac_tenant"
	ProjectLabel = "osac_project"
)

// SnapshotSource supplies the current inventory snapshot.
type SnapshotSource interface {
	Snapshot(now time.Time) (*inventory.Snapshot, bool)
}

// HandlerConfig configures the stamping handler.
type HandlerConfig struct {
	// Upstream is Thanos Receive's remote-write URL.
	Upstream *url.URL
	// Snapshot supplies the tenant attribution. Required.
	Snapshot SnapshotSource
	// Now is the clock the snapshot is read with. Optional.
	Now func() time.Time
	// MaxBodyBytes caps one remote-write request. Optional.
	MaxBodyBytes int64
	// Client sends forwarded requests. Optional.
	Client *http.Client
}

// attribution is the flattened series-key mapping built from a snapshot.
type attribution struct {
	vm        map[string]string // namespace/name -> tenant|tenant/project
	pod       map[string]string // namespace -> tenant|tenant/project
	volume    map[string]string // namespace/name -> tenant|tenant/project
	cluster   map[string]string // cluster name -> tenant|tenant/project
	fallback  map[string]string // namespace -> tenant|tenant/project
	organized map[string]bool   // series already stamped by this proxy
}

// key joins the tenant and, when set, the project.
func key(tenant, project string) string {
	if project == "" {
		return tenant
	}
	return tenant + "/" + project
}

// buildAttribution flattens a snapshot into lookup tables. The tables are
// immutable once built; the handler swaps the whole structure atomically when
// a new snapshot arrives.
func buildAttribution(snapshot *inventory.Snapshot) *attribution {
	a := &attribution{
		vm:        map[string]string{},
		pod:       map[string]string{},
		volume:    map[string]string{},
		cluster:   map[string]string{},
		fallback:  map[string]string{},
		organized: map[string]bool{},
	}
	for tenant, org := range snapshot.Organizations {
		for _, namespace := range org.Namespaces {
			if _, ok := a.fallback[namespace]; !ok {
				a.fallback[namespace] = key(tenant, "")
			}
		}
		for project, scope := range org.Projects {
			projectKey := key(tenant, project)
			for _, vmNamespace := range scope.VMNamespaces {
				a.pod[vmNamespace] = projectKey
			}
			for _, tenantNamespace := range scope.TenantNamespaces {
				a.pod[tenantNamespace] = projectKey
			}
			for _, name := range scope.VMNames {
				a.vm[name] = projectKey
			}
			for _, name := range scope.VolumeNames {
				a.volume[name] = projectKey
			}
			for _, name := range scope.ClusterNames {
				a.cluster[name] = projectKey
			}
			for _, namespace := range scope.HostedNamespaces {
				a.fallback[namespace] = projectKey
			}
		}
		// Organization-level namespaces are the fallback: only set them when
		// no project claimed the namespace.
		for _, namespace := range org.Namespaces {
			if _, ok := a.fallback[namespace]; !ok {
				a.fallback[namespace] = key(tenant, "")
			}
		}
	}
	return a
}

// stamperHandler holds the current attribution and serves remote-write.
type stamperHandler struct {
	upstream     *url.URL
	snapshot     SnapshotSource
	now          func() time.Time
	maxBodyBytes int64
	client       *http.Client

	mu          sync.Mutex
	current     *attribution
	currentSeen bool
}

// NewHandler builds the stamping remote-write handler.
func NewHandler(cfg HandlerConfig) (http.Handler, error) {
	if cfg.Upstream == nil {
		return nil, fmt.Errorf("stamper: upstream URL is required")
	}
	if cfg.Snapshot == nil {
		return nil, fmt.Errorf("stamper: snapshot source is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 32 << 20
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: time.Minute}
	}
	handler := &stamperHandler{
		upstream:     cfg.Upstream,
		snapshot:     cfg.Snapshot,
		now:          cfg.Now,
		maxBodyBytes: cfg.MaxBodyBytes,
		client:       cfg.Client,
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/receive", handler)
	return mux, nil
}

// ServeHTTP stamps the request and forwards it to Receive. A snapshot that is
// not yet available or that names zero organizations stamps nothing; the
// write still goes through so the platform's own series are not lost.
func (h *stamperHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > h.maxBodyBytes {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err := h.refresh(); err != nil {
		http.Error(w, fmt.Sprintf("snapshot: %v", err), http.StatusInternalServerError)
		return
	}
	body := http.MaxBytesReader(w, r.Body, h.maxBodyBytes)
	raw, err := readAll(body)
	if err != nil {
		http.Error(w, "reading body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if encoding := r.Header.Get("Content-Encoding"); encoding != "snappy" {
		http.Error(w, "unsupported Content-Encoding: remote write requires snappy", http.StatusUnsupportedMediaType)
		return
	}
	stamped, err := h.stamp(raw)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	forward, err := http.NewRequestWithContext(r.Context(), http.MethodPost, h.upstream.String(), bytesReader(stamped))
	if err != nil {
		http.Error(w, "building upstream request: "+err.Error(), http.StatusInternalServerError)
		return
	}
	forward.Header.Set("Content-Type", "application/x-protobuf")
	forward.Header.Set("Content-Encoding", "snappy")
	forward.Header.Set("User-Agent", "osac-metrics-stamper")
	forward.ContentLength = int64(len(stamped))

	response, err := h.client.Do(forward)
	if err != nil {
		http.Error(w, "forwarding to receive: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	w.WriteHeader(response.StatusCode)
}

// refresh swaps in the attribution for the newest snapshot. A snapshot that
// reports unavailable keeps the previous attribution: the proxy prefers
// slightly stale attribution over stamping nothing.
func (h *stamperHandler) refresh() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	snapshot, ok := h.snapshot.Snapshot(h.now())
	if !ok {
		if !h.currentSeen {
			// No snapshot yet: stamp nothing rather than block all writes.
			h.current = &attribution{
				vm:        map[string]string{},
				pod:       map[string]string{},
				volume:    map[string]string{},
				cluster:   map[string]string{},
				fallback:  map[string]string{},
				organized: map[string]bool{},
			}
			h.currentSeen = true
		}
		return nil
	}
	h.current = buildAttribution(snapshot)
	h.currentSeen = true
	return nil
}

// attributionFor returns the current attribution tables.
func (h *stamperHandler) attributionFor() *attribution {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.current == nil {
		return &attribution{
			vm:        map[string]string{},
			pod:       map[string]string{},
			volume:    map[string]string{},
			cluster:   map[string]string{},
			fallback:  map[string]string{},
			organized: map[string]bool{},
		}
	}
	return h.current
}

// seriesLabels extracts the labels a stamp is decided from.
type seriesLabels struct {
	name      string
	namespace string
	pod       string
	volume    string
	cluster   string
	existing  map[string]string
}

// stamp decodes the request, stamps matching series, and re-encodes it.
func (h *stamperHandler) stamp(body []byte) ([]byte, error) {
	raw, err := snappy.Decode(nil, body)
	if err != nil {
		return nil, fmt.Errorf("decoding snappy payload: %w", err)
	}
	a := h.attributionFor()
	encoded := make([]byte, 0, len(raw))
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		if n < 0 {
			return nil, fmt.Errorf("malformed remote-write request: tag")
		}
		field := raw
		raw = raw[n:]
		if num == 1 && typ == protowire.BytesType {
			value, m := protowire.ConsumeBytes(raw)
			if m < 0 {
				return nil, fmt.Errorf("malformed remote-write request: timeseries")
			}
			raw = raw[m:]
			series, err := rewriteTimeSeries(value, a)
			if err != nil {
				return nil, err
			}
			encoded = protowire.AppendTag(encoded, 1, protowire.BytesType)
			encoded = protowire.AppendBytes(encoded, series)
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, raw)
		if m < 0 {
			return nil, fmt.Errorf("malformed remote-write request: field")
		}
		encoded = append(encoded, field[:n+m]...)
		raw = raw[m:]
	}
	return snappy.Encode(nil, encoded), nil
}

// rewriteTimeSeries stamps one timeseries when the attribution matches it.
// Series the writer already attributed are left untouched: the writer's own
// claim is never trusted, but a second proxy hop must not re-stamp.
func rewriteTimeSeries(series []byte, a *attribution) ([]byte, error) {
	var labels []wireLabel
	var rest [][]byte
	for len(series) > 0 {
		num, typ, n := protowire.ConsumeTag(series)
		if n < 0 {
			return nil, fmt.Errorf("malformed timeseries: tag")
		}
		field := series
		series = series[n:]
		if num == 1 && typ == protowire.BytesType {
			value, m := protowire.ConsumeBytes(series)
			if m < 0 {
				return nil, fmt.Errorf("malformed timeseries: label")
			}
			series = series[m:]
			label, err := decodeLabel(value)
			if err != nil {
				return nil, err
			}
			labels = append(labels, label)
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, series)
		if m < 0 {
			return nil, fmt.Errorf("malformed timeseries: field")
		}
		rest = append(rest, append([]byte(nil), field[:n+m]...))
		series = series[m:]
	}

	metricName, namespace, pod, volume, cluster := "", "", "", "", ""
	for _, label := range labels {
		switch label.name {
		case "__name__":
			metricName = label.value
		case "namespace":
			namespace = label.value
		case "pod":
			pod = label.value
		case "persistentvolumeclaim":
			volume = label.value
		case "cluster":
			cluster = label.value
		}
	}

	stampKey := ""
	if attributed, ok := a.vm[pod]; ok {
		// The `name` label carries the VM name on kubevirt_vmi_* series and
		// the `pod` label carries the launcher pod on container_ series.
		stampKey = attributed
	}
	if attributed, ok := a.volume[volumeKey(namespace, volume)]; ok {
		stampKey = attributed
	}
	if attributed, ok := a.cluster[cluster]; ok {
		stampKey = attributed
	}
	if attributed, ok := a.pod[namespace]; ok {
		stampKey = attributed
	} else if attributed, ok := a.fallback[namespace]; ok {
		stampKey = attributed
	}

	rewritten := make([]wireLabel, 0, len(labels)+2)
	for _, label := range labels {
		if label.name == TenantLabel || label.name == ProjectLabel {
			// The proxy owns these labels: strip whatever the writer set and
			// stamp from the inventory below.
			continue
		}
		if label.name == "name" && strings.HasPrefix(metricName, "kubevirt_vmi_") {
			if attributed, ok := a.vm[label.value]; ok {
				stampKey = attributed
			}
		}
		rewritten = append(rewritten, label)
	}
	if stampKey != "" {
		tenant, project, _ := strings.Cut(stampKey, "/")
		rewritten = append(rewritten, wireLabel{name: TenantLabel, value: tenant})
		if project != "" {
			rewritten = append(rewritten, wireLabel{name: ProjectLabel, value: project})
		}
	}
	sort.Slice(rewritten, func(i, j int) bool { return rewritten[i].name < rewritten[j].name })

	out := make([]byte, 0, len(series))
	for _, label := range rewritten {
		out = protowire.AppendTag(out, 1, protowire.BytesType)
		out = protowire.AppendBytes(out, encodeLabel(label))
	}
	for _, field := range rest {
		out = append(out, field...)
	}
	return out, nil
}

func podKey(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}

func volumeKey(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}
