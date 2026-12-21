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

package stamper

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/golang/snappy"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/osac-project/osac/osac-observability/internal/inventory"
)

// fakeSource serves one snapshot and reports its availability.
type fakeSource struct {
	snapshot  *inventory.Snapshot
	available bool
}

func (s *fakeSource) Snapshot(time.Time) (*inventory.Snapshot, bool) {
	return s.snapshot, s.available
}

func testSnapshot() *inventory.Snapshot {
	return inventory.BuildSnapshot([]inventory.Object{
		{
			Kind:        inventory.KindComputeInstances,
			UID:         "ci-1",
			Tenant:      "org-a",
			Project:     "proj-1",
			HasProject:  true,
			VMNamespace: "tenant-a-vms",
			VMName:      "vm-alpha",
		},
		{
			Kind:        inventory.KindComputeInstances,
			UID:         "ci-2",
			Tenant:      "org-a",
			Project:     "proj-2",
			HasProject:  true,
			VMNamespace: "tenant-a-vms",
			VMName:      "vm-beta",
		},
		{
			Kind:      inventory.KindVolumes,
			UID:       "vol-1",
			Tenant:    "org-b",
			Namespace: "tenant-b-volumes",
			Name:      "pvc-gamma",
		},
		{
			Kind:            inventory.KindClusterOrders,
			UID:             "co-1",
			Tenant:          "org-b",
			Project:         "proj-x",
			HasProject:      true,
			HostedCluster:   "cluster-b",
			HostedNamespace: "ns-b",
		},
	})
}

// writeRequest builds a snappy-encoded remote-write body from label sets.
func writeRequest(t *testing.T, series [][]wireLabel) []byte {
	t.Helper()
	body := []byte{}
	for _, labels := range series {
		entry := []byte{}
		for _, label := range labels {
			entry = protowire.AppendTag(entry, 1, protowire.BytesType)
			entry = protowire.AppendBytes(entry, encodeLabel(label))
		}
		body = protowire.AppendTag(body, 1, protowire.BytesType)
		body = protowire.AppendBytes(body, entry)
	}
	return snappy.Encode(nil, body)
}

// decodeSeries extracts the label sets from a snappy remote-write body.
func decodeSeries(t *testing.T, body []byte) [][]wireLabel {
	t.Helper()
	raw, err := snappy.Decode(nil, body)
	if err != nil {
		t.Fatalf("snappy decode: %v", err)
	}
	var out [][]wireLabel
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		if n < 0 {
			t.Fatalf("tag")
		}
		raw = raw[n:]
		if num == 1 && typ == protowire.BytesType {
			value, m := protowire.ConsumeBytes(raw)
			if m < 0 {
				t.Fatalf("timeseries")
			}
			raw = raw[m:]
			var labels []wireLabel
			for len(value) > 0 {
				labelNum, labelTyp, ln := protowire.ConsumeTag(value)
				if ln < 0 {
					t.Fatalf("label tag")
				}
				value = value[ln:]
				if labelNum == 1 && labelTyp == protowire.BytesType {
					labelValue, lm := protowire.ConsumeBytes(value)
					if lm < 0 {
						t.Fatalf("label bytes")
					}
					value = value[lm:]
					label, err := decodeLabel(labelValue)
					if err != nil {
						t.Fatalf("decodeLabel: %v", err)
					}
					labels = append(labels, label)
					continue
				}
				lm := protowire.ConsumeFieldValue(labelNum, labelTyp, value)
				if lm < 0 {
					t.Fatalf("label field")
				}
				value = value[lm:]
			}
			out = append(out, labels)
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, raw)
		if m < 0 {
			t.Fatalf("field")
		}
		raw = raw[m:]
	}
	return out
}

func labelsMap(labels []wireLabel) map[string]string {
	out := map[string]string{}
	for _, label := range labels {
		out[label.name] = label.value
	}
	return out
}

func findSeries(t *testing.T, body []byte, name string) map[string]string {
	t.Helper()
	for _, labels := range decodeSeries(t, body) {
		m := labelsMap(labels)
		if m["__name__"] == name {
			return m
		}
	}
	t.Fatalf("series %q not found in response", name)
	return nil
}

// TestStampAttributesVMSeriesByNamespace checks that kubevirt_vmi_* series
// with the VM name and the tenant VM namespace get the project stamp.
func TestStampAttributesVMSeriesByName(t *testing.T) {
	a := buildAttribution(testSnapshot())
	body := writeRequest(t, [][]wireLabel{
		{
			{name: "__name__", value: "kubevirt_vmi_memory_available_bytes"},
			{name: "name", value: "vm-alpha"},
			{name: "namespace", value: "tenant-a-vms"},
		},
	})
	out, err := rewriteTimeSeries(seriesBytes(t, body), a)
	if err != nil {
		t.Fatalf("rewriteTimeSeries: %v", err)
	}
	labels := decodeOneSeries(t, out)
	if labels[TenantLabel] != "org-a" {
		t.Fatalf("osac_tenant = %q, want org-a", labels[TenantLabel])
	}
	if labels[ProjectLabel] != "proj-1" {
		t.Fatalf("osac_project = %q, want proj-1", labels[ProjectLabel])
	}
}

// TestStampAttributesByPodNamespace checks the launcher-pod path: container_
// series carry a pod name whose prefix is not the VM name, but the namespace
// still attributes the series.
func TestStampAttributesByPodNamespace(t *testing.T) {
	a := buildAttribution(testSnapshot())
	body := writeRequest(t, [][]wireLabel{
		{
			{name: "__name__", value: "container_memory_working_set_bytes"},
			{name: "pod", value: "virt-launcher-vm-beta-abcde"},
			{name: "namespace", value: "tenant-a-vms"},
		},
	})
	out, err := rewriteTimeSeries(seriesBytes(t, body), a)
	if err != nil {
		t.Fatalf("rewriteTimeSeries: %v", err)
	}
	labels := decodeOneSeries(t, out)
	if labels[TenantLabel] != "org-a" || labels[ProjectLabel] != "proj-2" {
		t.Fatalf("stamps = %q/%q, want org-a/proj-2", labels[TenantLabel], labels[ProjectLabel])
	}
}

// TestStampVolume checks the PVC path: the volume's backing PVC name stamps
// kube_persistentvolumeclaim_* series.
func TestStampVolume(t *testing.T) {
	a := buildAttribution(testSnapshot())
	body := writeRequest(t, [][]wireLabel{
		{
			{name: "__name__", value: "kube_persistentvolumeclaim_bytes"},
			{name: "persistentvolumeclaim", value: "pvc-gamma"},
			{name: "namespace", value: "tenant-b-volumes"},
		},
	})
	out, err := rewriteTimeSeries(seriesBytes(t, body), a)
	if err != nil {
		t.Fatalf("rewriteTimeSeries: %v", err)
	}
	labels := decodeOneSeries(t, out)
	if labels[TenantLabel] != "org-b" {
		t.Fatalf("osac_tenant = %q, want org-b", labels[TenantLabel])
	}
	if _, ok := labels[ProjectLabel]; ok {
		t.Fatalf("osac_project = %q, want absent for a volume with no project", labels[ProjectLabel])
	}
}

// TestStampCluster checks the cluster label path from a ClusterOrder.
func TestStampCluster(t *testing.T) {
	a := buildAttribution(testSnapshot())
	body := writeRequest(t, [][]wireLabel{
		{
			{name: "__name__", value: "up"},
			{name: "cluster", value: "cluster-b"},
		},
	})
	out, err := rewriteTimeSeries(seriesBytes(t, body), a)
	if err != nil {
		t.Fatalf("rewriteTimeSeries: %v", err)
	}
	labels := decodeOneSeries(t, out)
	if labels[TenantLabel] != "org-b" || labels[ProjectLabel] != "proj-x" {
		t.Fatalf("stamps = %q/%q, want org-b/proj-x", labels[TenantLabel], labels[ProjectLabel])
	}
}

// TestPlatformSeriesUnstamped checks that platform series without a matching
// namespace pass through with no attribution labels.
func TestPlatformSeriesUnstamped(t *testing.T) {
	a := buildAttribution(testSnapshot())
	body := writeRequest(t, [][]wireLabel{
		{
			{name: "__name__", value: "osac_metering_records"},
			{name: "namespace", value: "osac"},
		},
	})
	out, err := rewriteTimeSeries(seriesBytes(t, body), a)
	if err != nil {
		t.Fatalf("rewriteTimeSeries: %v", err)
	}
	labels := decodeOneSeries(t, out)
	if _, ok := labels[TenantLabel]; ok {
		t.Fatalf("osac_tenant = %q, want absent", labels[TenantLabel])
	}
}

// TestWriterLabelsReplaced checks that a writer-supplied osac_tenant label is
// stripped and replaced by the inventory attribution.
func TestWriterLabelsReplaced(t *testing.T) {
	a := buildAttribution(testSnapshot())
	body := writeRequest(t, [][]wireLabel{
		{
			{name: "__name__", value: "kubevirt_vmi_memory_available_bytes"},
			{name: "name", value: "vm-alpha"},
			{name: "namespace", value: "tenant-a-vms"},
			{name: TenantLabel, value: "evil-tenant"},
		},
	})
	out, err := rewriteTimeSeries(seriesBytes(t, body), a)
	if err != nil {
		t.Fatalf("rewriteTimeSeries: %v", err)
	}
	labels := decodeOneSeries(t, out)
	if labels[TenantLabel] != "org-a" {
		t.Fatalf("osac_tenant = %q, want org-a (writer value replaced)", labels[TenantLabel])
	}
}

// TestHandlerForwardsAndStamps runs the HTTP handler end to end against a
// fake Receive and asserts the stamped body and status code.
func TestHandlerForwardsAndStamps(t *testing.T) {
	var received []byte
	receive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := readAll(r.Body)
		if err != nil {
			t.Errorf("receive read: %v", err)
		}
		received = body
		w.WriteHeader(http.StatusOK)
	}))
	defer receive.Close()
	upstream, err := url.Parse(receive.URL)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	handler, err := NewHandler(HandlerConfig{
		Upstream: upstream,
		Snapshot: &fakeSource{snapshot: testSnapshot(), available: true},
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	body := writeRequest(t, [][]wireLabel{
		{
			{name: "__name__", value: "kubevirt_vmi_cpu_usage_seconds_total"},
			{name: "name", value: "vm-alpha"},
			{name: "namespace", value: "tenant-a-vms"},
		},
		{
			{name: "__name__", value: "up"},
			{name: "job", value: "platform"},
		},
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/receive", bytes.NewReader(body))
	request.Header.Set("Content-Encoding", "snappy")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", recorder.Code, recorder.Body.String())
	}
	labels := findSeries(t, received, "kubevirt_vmi_cpu_usage_seconds_total")
	if labels[TenantLabel] != "org-a" || labels[ProjectLabel] != "proj-1" {
		t.Fatalf("stamps = %q/%q, want org-a/proj-1", labels[TenantLabel], labels[ProjectLabel])
	}
	labels = findSeries(t, received, "up")
	if _, ok := labels[TenantLabel]; ok {
		t.Fatalf("osac_tenant = %q on platform series, want absent", labels[TenantLabel])
	}
}

// TestHandlerSnapshotUnavailableStillForwards checks the cold-start path: no
// snapshot yet means the write forwards unstamped instead of failing.
func TestHandlerSnapshotUnavailableStillForwards(t *testing.T) {
	var received []byte
	receive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := readAll(r.Body)
		received = body
		w.WriteHeader(http.StatusOK)
	}))
	defer receive.Close()
	upstream, _ := url.Parse(receive.URL)
	handler, err := NewHandler(HandlerConfig{
		Upstream: upstream,
		Snapshot: &fakeSource{available: false},
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	body := writeRequest(t, [][]wireLabel{
		{{name: "__name__", value: "up"}},
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/receive", bytes.NewReader(body))
	request.Header.Set("Content-Encoding", "snappy")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if len(received) == 0 {
		t.Fatal("receive got no body")
	}
}

// TestBuildAttributionEmptySnapshot checks the empty mapping is safe.
func TestBuildAttributionEmptySnapshot(t *testing.T) {
	a := buildAttribution(&inventory.Snapshot{Organizations: map[string]*inventory.Organization{}})
	body := writeRequest(t, [][]wireLabel{
		{{name: "__name__", value: "up"}, {name: "namespace", value: "anything"}},
	})
	out, err := rewriteTimeSeries(seriesBytes(t, body), a)
	if err != nil {
		t.Fatalf("rewriteTimeSeries: %v", err)
	}
	if _, ok := decodeOneSeries(t, out)[TenantLabel]; ok {
		t.Fatal("osac_tenant stamped from empty snapshot")
	}
}

// seriesBytes extracts the first timeseries field bytes from a full request
// body for a direct rewriteTimeSeries call.
func seriesBytes(t *testing.T, body []byte) []byte {
	t.Helper()
	raw, err := snappy.Decode(nil, body)
	if err != nil {
		t.Fatalf("snappy decode: %v", err)
	}
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		if n < 0 {
			t.Fatalf("tag")
		}
		raw = raw[n:]
		if num == 1 && typ == protowire.BytesType {
			value, m := protowire.ConsumeBytes(raw)
			if m < 0 {
				t.Fatalf("timeseries bytes")
			}
			return value
		}
		m := protowire.ConsumeFieldValue(num, typ, raw)
		if m < 0 {
			t.Fatalf("field")
		}
		raw = raw[m:]
	}
	t.Fatal("no timeseries in body")
	return nil
}

// decodeOneSeries reads the label map from one encoded timeseries.
func decodeOneSeries(t *testing.T, series []byte) map[string]string {
	t.Helper()
	var labels []wireLabel
	for len(series) > 0 {
		num, typ, n := protowire.ConsumeTag(series)
		if n < 0 {
			t.Fatalf("series tag")
		}
		series = series[n:]
		if num == 1 && typ == protowire.BytesType {
			value, m := protowire.ConsumeBytes(series)
			if m < 0 {
				t.Fatalf("label bytes")
			}
			series = series[m:]
			label, err := decodeLabel(value)
			if err != nil {
				t.Fatalf("decodeLabel: %v", err)
			}
			labels = append(labels, label)
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, series)
		if m < 0 {
			t.Fatalf("series field")
		}
		series = series[m:]
	}
	return labelsMap(labels)
}
