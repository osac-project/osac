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

package networktask

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func result(t *testing.T, raw string) Result {
	t.Helper()
	var r Result
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func expectReject(t *testing.T, err error, reason string) {
	t.Helper()
	var reject *RejectError
	if !errors.As(err, &reject) || reject.Reason != reason {
		t.Fatalf("got %v, want rejection %q", err, reason)
	}
}

func TestLayout(t *testing.T) {
	cases := []struct {
		plan                     v1alpha1.SubnetAddressPlan
		overlay, physical, lbVip []string
	}{
		{v1alpha1.SubnetAddressPlan{Overlay: 8, Fabric: 4, LBVIP: 4}, []string{"10.0.1.0/25"}, []string{"10.0.1.128/26"}, []string{"10.0.1.192/26"}},
		{v1alpha1.SubnetAddressPlan{Overlay: 12, Fabric: 4}, []string{"10.0.1.0/25", "10.0.1.128/26"}, []string{"10.0.1.192/26"}, []string{}},
		{v1alpha1.SubnetAddressPlan{Overlay: 16}, []string{"10.0.1.0/24"}, []string{}, []string{}},
		{v1alpha1.SubnetAddressPlan{Overlay: 9, Fabric: 4, LBVIP: 3},
			[]string{"10.0.1.0/25", "10.0.1.128/28"},
			[]string{"10.0.1.144/28", "10.0.1.160/27", "10.0.1.192/28"},
			[]string{"10.0.1.208/28", "10.0.1.224/27"}},
		{v1alpha1.SubnetAddressPlan{Fabric: 12, LBVIP: 4}, []string{}, []string{"10.0.1.0/25", "10.0.1.128/26"}, []string{"10.0.1.192/26"}},
		{v1alpha1.SubnetAddressPlan{Fabric: 16}, []string{}, []string{"10.0.1.0/24"}, []string{}},
	}
	for _, tc := range cases {
		ipam, err := Layout("10.0.1.0/24", tc.plan)
		if err != nil {
			t.Fatal(err)
		}
		if ipam.GatewayIPv4 != "10.0.1.1" || !reflect.DeepEqual(ipam.OverlayIPv4CIDRs, tc.overlay) ||
			!reflect.DeepEqual(ipam.PhysicalIPv4CIDRs, tc.physical) || !reflect.DeepEqual(ipam.LBVIPIPv4CIDRs, tc.lbVip) {
			t.Fatalf("plan %+v: got %+v", tc.plan, ipam)
		}
	}
	static, err := StaticLayout("10.0.1.0/24")
	if err != nil || !reflect.DeepEqual(static, &v1alpha1.SubnetIPAM{GatewayIPv4: "10.0.1.1",
		OverlayIPv4CIDRs: []string{"10.0.1.0/24"}, PhysicalIPv4CIDRs: []string{}, LBVIPIPv4CIDRs: []string{}}) {
		t.Fatalf("static: %+v %v", static, err)
	}
	ipam, err := Layout("10.0.1.0/26", v1alpha1.SubnetAddressPlan{Overlay: 8, Fabric: 4, LBVIP: 4})
	if err != nil || !reflect.DeepEqual(ipam.LBVIPIPv4CIDRs, []string{"10.0.1.48/28"}) {
		t.Fatalf("/26: %+v %v", ipam, err)
	}
	for _, bad := range []struct {
		cidr string
		plan v1alpha1.SubnetAddressPlan
	}{
		{"10.0.1.0/24", v1alpha1.SubnetAddressPlan{Overlay: 8}},
		{"10.0.1.1/24", v1alpha1.SubnetAddressPlan{Overlay: 16}},
		{"10.0.1.0/29", v1alpha1.SubnetAddressPlan{Overlay: 16}},
	} {
		if _, err := Layout(bad.cidr, bad.plan); err == nil {
			t.Fatalf("%s %+v accepted", bad.cidr, bad.plan)
		}
	}
	vars := IPAMVars(&v1alpha1.SubnetIPAM{GatewayIPv4: "10.0.1.1", OverlayIPv4CIDRs: []string{"10.0.1.0/24"}})
	data, _ := json.Marshal(vars)
	if string(data) != `{"gateway_ipv4":"10.0.1.1","lb_vip_ipv4_cidrs":[],"overlay_ipv4_cidrs":["10.0.1.0/24"],"physical_ipv4_cidrs":[]}` {
		t.Fatalf("ipam vars %s", data)
	}
}

func TestReadArtifacts(t *testing.T) {
	a := readArtifacts(json.RawMessage(`{"osac_result":{"backend_id":"x"},"osac_error":{"message":"m","retryable":true},"other":1}`))
	if a.osacError == nil || !a.osacError.Retryable || a.result["backend_id"] == nil {
		t.Fatalf("%+v", a)
	}
	for _, bad := range []string{
		`{"osac_error":{"message":"","retryable":true}}`,
		`{"osac_error":{"message":"m"}}`,
		`{"osac_error":{"message":1,"retryable":true}}`,
		`{"osac_error":"boom"}`,
		`{"osac_error":{"message":"m","retryable":"true"}}`,
		`{"osac_error":{"message":"m","retryable":true,"extra":"x"}}`,
	} {
		if a := readArtifacts(json.RawMessage(bad)); a.osacError != nil || !a.malformedError {
			t.Fatalf("%s accepted", bad)
		}
	}
	if a := readArtifacts(json.RawMessage(`{"osac_error":{"message":"m","retryable":false}}`)); a.osacError == nil || a.osacError.Retryable || a.malformedError {
		t.Fatalf("valid non-retryable error rejected: %+v", a)
	}
	if a := readArtifacts(json.RawMessage(`{"osac_error":null}`)); a.malformedError || a.osacError != nil {
		t.Fatalf("null error artifact was not treated as absent: %+v", a)
	}
	if a := readArtifacts(json.RawMessage(`{"osac_result":[1]}`)); !a.malformedResult {
		t.Fatal("list osac_result accepted")
	}
}

func TestParseBackendID(t *testing.T) {
	if id, err := ParseBackendID(result(t, `{"backend_id":"vpc-1"}`)); err != nil || id != "vpc-1" {
		t.Fatal(id, err)
	}
	if id, err := ParseBackendID(result(t, `{}`)); err != nil || id != "" {
		t.Fatal(id, err)
	}
	_, err := ParseBackendID(result(t, `{"backend_id":1}`))
	expectReject(t, err, "backend_id must be a string")
	_, err = ParseBackendID(result(t, `{"vpc_id":"1"}`))
	expectReject(t, err, `undefined output "vpc_id"`)
}

func TestParseVirtualNetworkResult(t *testing.T) {
	ok := map[string]struct {
		raw, networkType, id string
		l3                   int32
	}{
		"l3_vni only":       {`{"l3_vni":20001}`, "evpn", "", 20001},
		"backend_id and l3": {`{"backend_id":"x","l3_vni":20001}`, "evpn", "x", 20001},
		"minimum":           {`{"l3_vni":1}`, "evpn", "", 1},
		"maximum":           {`{"l3_vni":16777215}`, "evpn", "", 16777215},
		"no type":           {`{"backend_id":"x"}`, "", "x", 0},
		"no type empty":     {`{}`, "", "", 0},
	}
	for name, tc := range ok {
		id, l3, err := ParseVirtualNetworkResult(result(t, tc.raw), tc.networkType)
		if err != nil || id != tc.id || l3 != tc.l3 {
			t.Fatalf("%s: got (%q, %d, %v)", name, id, l3, err)
		}
	}
	const vniRule = "l3_vni must be an integer from 1 to 16777215"
	bad := map[string]struct {
		raw, networkType, reason string
	}{
		"missing":           {`{}`, "evpn", `missing required output "l3_vni"`},
		"string":            {`{"l3_vni":"20001"}`, "evpn", vniRule},
		"float":             {`{"l3_vni":20001.5}`, "evpn", vniRule},
		"zero":              {`{"l3_vni":0}`, "evpn", vniRule},
		"too large":         {`{"l3_vni":16777216}`, "evpn", vniRule},
		"extra key":         {`{"l3_vni":20001,"extra":1}`, "evpn", `undefined output "extra"`},
		"backend_id number": {`{"backend_id":1,"l3_vni":20001}`, "evpn", "backend_id must be a string"},
		"no type with l3":   {`{"l3_vni":1}`, "", "l3_vni returned without a network type"},
		"no type extra":     {`{"vpc_id":"1"}`, "", `undefined output "vpc_id"`},
	}
	for name, tc := range bad {
		_, _, err := ParseVirtualNetworkResult(result(t, tc.raw), tc.networkType)
		if err == nil {
			t.Fatalf("%s accepted", name)
		}
		expectReject(t, err, tc.reason)
	}
}

func TestParseNetworkSegment(t *testing.T) {
	seg, err := ParseNetworkSegment(result(t, `{"network_segment":{"type":"evpn","l2_vni":10100}}`), "evpn")
	if err != nil || *seg != (v1alpha1.NetworkSegment{Type: "evpn", L2VNI: 10100}) {
		t.Fatal(seg, err)
	}
	if seg, err := ParseNetworkSegment(result(t, `{}`), ""); err != nil || seg != nil {
		t.Fatal(seg, err)
	}
	const keys = "network_segment must have exactly the keys type, l2_vni"
	const vniRule = "network segment l2_vni must be an integer from 1 to 16777215"
	cases := map[string]struct {
		raw, networkType, reason string
	}{
		"without network type": {`{"network_segment":{"type":"evpn","l2_vni":1}}`, "", "network segment returned without a network type"},
		"missing":              {`{}`, "evpn", `missing required output "network_segment"`},
		"string VNI":           {`{"network_segment":{"type":"evpn","l2_vni":"10100"}}`, "evpn", vniRule},
		"float VNI":            {`{"network_segment":{"type":"evpn","l2_vni":10100.5}}`, "evpn", vniRule},
		"zero VNI":             {`{"network_segment":{"type":"evpn","l2_vni":0}}`, "evpn", vniRule},
		"too large VNI":        {`{"network_segment":{"type":"evpn","l2_vni":16777216}}`, "evpn", vniRule},
		"missing l2_vni":       {`{"network_segment":{"type":"evpn"}}`, "evpn", keys},
		"l3_vni in segment":    {`{"network_segment":{"type":"evpn","l2_vni":10100,"l3_vni":20001}}`, "evpn", keys},
		"wrong type":           {`{"network_segment":{"type":"vlan","l2_vni":1}}`, "evpn", "network segment type does not match the network type"},
		"extra key":            {`{"network_segment":{"type":"evpn","l2_vni":1,"rt":"x"}}`, "evpn", keys},
		"extra top-level key":  {`{"network_segment":{"type":"evpn","l2_vni":1},"x":1}`, "evpn", `undefined output "x"`},
	}
	for name, tc := range cases {
		_, err := ParseNetworkSegment(result(t, tc.raw), tc.networkType)
		if err == nil {
			t.Fatalf("%s accepted", name)
		}
		expectReject(t, err, tc.reason)
	}
}

func TestParseDHCPLease(t *testing.T) {
	ipam := &v1alpha1.SubnetIPAM{GatewayIPv4: "10.0.1.1", PhysicalIPv4CIDRs: []string{"10.0.1.128/26"}}
	mac := "aa:bb:cc:dd:ee:ff"
	lease, err := ParseDHCPLease(result(t, `{"dhcp_lease":{"ip_address":"10.0.1.130","mac_address":"aa:bb:cc:dd:ee:ff"}}`), mac, "10.0.1.0/24", ipam)
	if err != nil || lease.IPAddress != "10.0.1.130" {
		t.Fatal(lease, err)
	}
	cases := map[string]string{
		`{"dhcp_lease":{"ip_address":"10.0.1.130","mac_address":"aa:bb:cc:dd:ee:00"}}`:  "dhcp_lease.mac_address does not equal the interface MAC address",
		`{"dhcp_lease":{"ip_address":"10.0.1.10","mac_address":"aa:bb:cc:dd:ee:ff"}}`:   "dhcp_lease.ip_address is not in physical_ipv4_cidrs",
		`{"dhcp_lease":{"ip_address":"10.0.1.0130","mac_address":"aa:bb:cc:dd:ee:ff"}}`: `dhcp_lease.ip_address "10.0.1.0130" is not a canonical IPv4 address`,
		`{"dhcp_lease":{"ip_address":"10.0.1.130"}}`:                                    "dhcp_lease must have exactly the keys ip_address, mac_address",
		`{}`: `missing required output "dhcp_lease"`,
	}
	for raw, reason := range cases {
		_, err := ParseDHCPLease(result(t, raw), mac, "10.0.1.0/24", ipam)
		expectReject(t, err, reason)
	}
	// 0/1/0 plan: the gateway, network and broadcast addresses are in the physical range.
	all := &v1alpha1.SubnetIPAM{GatewayIPv4: "10.0.1.1", PhysicalIPv4CIDRs: []string{"10.0.1.0/24"}}
	for _, ip := range []string{"10.0.1.1", "10.0.1.0", "10.0.1.255"} {
		_, err := ParseDHCPLease(result(t, `{"dhcp_lease":{"ip_address":"`+ip+`","mac_address":"aa:bb:cc:dd:ee:ff"}}`), mac, "10.0.1.0/24", all)
		expectReject(t, err, "dhcp_lease.ip_address is the Subnet's network, broadcast or gateway address")
	}
}

func TestParseExternalIP(t *testing.T) {
	if a, err := ParseExternalIP(result(t, `{"external_ip":{"address":"198.51.100.19"}}`), "198.51.100.16/29"); err != nil || a != "198.51.100.19" {
		t.Fatal(a, err)
	}
	for _, pool := range []string{"198.51.100.18/31", "198.51.100.19/32"} {
		if _, err := ParseExternalIP(result(t, `{"external_ip":{"address":"198.51.100.19"}}`), pool); err != nil {
			t.Fatalf("%s: %v", pool, err)
		}
	}
	_, err := ParseExternalIP(result(t, `{"external_ip":{"address":"198.51.100.16"}}`), "198.51.100.16/29")
	expectReject(t, err, "external_ip.address is the pool's network or broadcast address")
	_, err = ParseExternalIP(result(t, `{"external_ip":{"address":"198.51.100.23"}}`), "198.51.100.16/29")
	expectReject(t, err, "external_ip.address is the pool's network or broadcast address")
	_, err = ParseExternalIP(result(t, `{"external_ip":{"address":"198.51.100.40"}}`), "198.51.100.16/29")
	expectReject(t, err, "external_ip.address is not in the pool")
	_, err = ParseExternalIP(result(t, `{"external_ip":{"address":"198.51.100.19/32"}}`), "198.51.100.16/29")
	expectReject(t, err, `external_ip.address "198.51.100.19/32" is not a canonical IPv4 address`)
}

func TestParseVMAttachment(t *testing.T) {
	scheme := testScheme(t)
	_ = corev1.AddToScheme(scheme)
	nad := func(name string) *unstructured.Unstructured {
		nad := &unstructured.Unstructured{}
		nad.SetAPIVersion("k8s.cni.cncf.io/v1")
		nad.SetKind("NetworkAttachmentDefinition")
		nad.SetNamespace("osac-vn-1")
		nad.SetName(name)
		return nad
	}
	now := metav1.Now()
	terminating := nad("osac-sn-4")
	terminating.SetDeletionTimestamp(&now)
	terminating.SetFinalizers([]string{"test/hold"})
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{Name: "osac-vn-1", Labels: map[string]string{TenantAnnotation: "tenant-a"}},
		&corev1.Namespace{Name: "osac-vn-2", Labels: map[string]string{TenantAnnotation: "tenant-a"}},
		&corev1.Namespace{Name: "osac-vn-3", Labels: map[string]string{TenantAnnotation: "tenant-a"},
			DeletionTimestamp: &now, Finalizers: []string{"test/hold"}},
		&corev1.Namespace{Name: "unlabelled"},
		nad("osac-sn-2"), terminating,
	).Build()
	const primary, secondary = "", "osac-vn-1" // the vm_namespace of the input
	for _, tc := range []struct {
		name, raw, tenant, vmNamespace string
		want                           v1alpha1.NetworkAttachmentVMAttachment
		reject, retry                  string
	}{
		{name: "primary", raw: `{"namespace":"osac-vn-1"}`, vmNamespace: primary,
			want: v1alpha1.NetworkAttachmentVMAttachment{Namespace: "osac-vn-1"}},
		{name: "secondary", raw: `{"namespace":"osac-vn-1","network":"osac-sn-2"}`, vmNamespace: secondary,
			want: v1alpha1.NetworkAttachmentVMAttachment{Namespace: "osac-vn-1", Network: "osac-sn-2"}},
		{name: "no namespace", raw: `{}`, reject: "vm_attachment must have exactly the keys namespace"},
		{name: "missing namespace", raw: `{"namespace":"missing"}`, reject: "vm_attachment namespace missing does not exist"},
		{name: "unlabelled namespace", raw: `{"namespace":"unlabelled"}`,
			reject: "vm_attachment namespace unlabelled is not labelled osac.openshift.io/tenant with the tenant"},
		{name: "namespace of another tenant", raw: `{"namespace":"osac-vn-1"}`, tenant: "tenant-b",
			reject: "vm_attachment namespace osac-vn-1 is not labelled osac.openshift.io/tenant with the tenant"},
		{name: "namespace that is being deleted", raw: `{"namespace":"osac-vn-3"}`,
			retry: "vm_attachment namespace osac-vn-3 is being deleted"},
		{name: "network that is being deleted", raw: `{"namespace":"osac-vn-1","network":"osac-sn-4"}`, vmNamespace: secondary,
			retry: "vm_attachment network osac-sn-4 in namespace osac-vn-1 is being deleted"},
		{name: "network on a primary interface", raw: `{"namespace":"osac-vn-1","network":"osac-sn-2"}`, vmNamespace: primary,
			reject: "vm_attachment must have exactly the keys namespace"},
		{name: "undefined key", raw: `{"namespace":"osac-vn-1","network":"osac-sn-2","binding":{}}`, vmNamespace: secondary,
			reject: "vm_attachment must have exactly the keys namespace, network"},
		{name: "no network on a secondary interface", raw: `{"namespace":"osac-vn-1"}`, vmNamespace: secondary,
			reject: "vm_attachment must have exactly the keys namespace, network"},
		{name: "another namespace of the tenant", raw: `{"namespace":"osac-vn-2","network":"osac-sn-2"}`, vmNamespace: secondary,
			reject: "vm_attachment.namespace osac-vn-2 is not the namespace of the VM's primary interface"},
		{name: "network that does not exist", raw: `{"namespace":"osac-vn-1","network":"osac-sn-3"}`, vmNamespace: secondary,
			reject: "vm_attachment network osac-sn-3 does not exist in namespace osac-vn-1"},
		{name: "network that is not a string", raw: `{"namespace":"osac-vn-1","network":5}`, vmNamespace: secondary,
			reject: "vm_attachment.network must be the name of a NetworkAttachmentDefinition"},
		{name: "empty network", raw: `{"namespace":"osac-vn-1","network":""}`, vmNamespace: secondary,
			reject: "vm_attachment.network must be the name of a NetworkAttachmentDefinition"},
		// Multus reads <namespace>/<name> as a network of that other namespace.
		{name: "network of another namespace", raw: `{"namespace":"osac-vn-1","network":"osac-vn-2/osac-sn-2"}`, vmNamespace: secondary,
			reject: "vm_attachment.network must be the name of a NetworkAttachmentDefinition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant := tc.tenant
			if tenant == "" {
				tenant = "tenant-a"
			}
			got, err := ParseVMAttachment(context.Background(), c, result(t, `{"vm_attachment":`+tc.raw+`}`), tenant, tc.vmNamespace)
			if tc.reject != "" {
				expectReject(t, err, tc.reject)
				return
			}
			if tc.retry != "" {
				var retry *RetryError
				if !errors.As(err, &retry) || retry.Reason != tc.retry {
					t.Fatalf("got %v, want a RetryError %q", err, tc.retry)
				}
				return
			}
			if err != nil || *got != tc.want {
				t.Fatal(got, err)
			}
		})
	}
	_, err := ParseVMAttachment(context.Background(), c, result(t, `{"vm_attachment":{"namespace":"osac-vn-1"},"labels":{}}`), "tenant-a", primary)
	expectReject(t, err, `undefined output "labels"`)
	_, err = ParseVMAttachment(context.Background(), c, result(t, `{"vm_attachment":{"namespace":"unlabelled"}}`), "", primary)
	expectReject(t, err, "the NetworkAttachment has no tenant")

	// A cluster without the CRD has no such network. Any other read error is
	// returned instead of rejecting the result, so the read is repeated.
	readError := func(failure error) error {
		failing := interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if key.Name == "osac-sn-2" {
				return failure
			}
			return c.Get(ctx, key, obj, opts...)
		}})
		_, err := ParseVMAttachment(context.Background(), failing, result(t, `{"vm_attachment":{"namespace":"osac-vn-1","network":"osac-sn-2"}}`), "tenant-a", secondary)
		return err
	}
	expectReject(t, readError(&meta.NoKindMatchError{GroupKind: networkAttachmentDefinitionGVK.GroupKind()}),
		"vm_attachment network osac-sn-2 does not exist in namespace osac-vn-1")
	down := errors.New("connection refused")
	if err := readError(down); !errors.Is(err, down) {
		t.Fatalf("a failed read must not reject the result: %v", err)
	}
}

func TestSnapshotAndInput(t *testing.T) {
	co := &v1alpha1.ClusterOrder{
		Name: "co", Namespace: "ns", UID: "uid-co", Generation: 3,
		Labels:      map[string]string{"osac.openshift.io/clusterorder-uuid": "c1"},
		Annotations: map[string]string{TenantAnnotation: "tenant-a"}, Spec: v1alpha1.ClusterOrderSpec{TemplateID: "t", PullSecret: "secret"}}
	snap, err := Snapshot(co, "ClusterOrder", co.Spec)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(snap)
	want := `{"apiVersion":"osac.openshift.io/v1alpha1","id":"c1","kind":"ClusterOrder","metadata":{"generation":3,"name":"co","namespace":"ns","uid":"uid-co"},"spec":{}}`
	if string(data) != want {
		t.Fatalf("got %s", data)
	}
	sg := &v1alpha1.SecurityGroup{Name: "sg", Labels: map[string]string{"osac.openshift.io/securitygroup-uuid": "g1"},
		Spec: v1alpha1.SecurityGroupSpec{VirtualNetwork: "vn1", IngressRules: []v1alpha1.SecurityRule{{Protocol: "all", SourceCIDR: "10.0.0.0/8"}}}}
	snap, _ = Snapshot(sg, "SecurityGroup", sg.Spec, "ingressRules", "egressRules")
	spec := snap["spec"].(map[string]any)
	if _, ok := spec["virtualNetwork"]; ok || spec["ingressRules"] == nil {
		t.Fatalf("spec %v", spec)
	}
	input := NewInput(co, "ClusterOrder", snap)
	if input["tenant"] != "tenant-a" {
		t.Fatal("tenant missing")
	}
	pool := &v1alpha1.ExternalIPPool{Annotations: map[string]string{TenantAnnotation: "x"}}
	if _, ok := NewInput(pool, "ExternalIPPool", nil)["tenant"]; ok {
		t.Fatal("pool input has tenant")
	}
	na := &v1alpha1.NetworkAttachment{Spec: v1alpha1.NetworkAttachmentSpec{Target: v1alpha1.NetworkAttachmentTarget{Kind: "ComputeInstance", ID: "ci-1"}}}
	if APIID(na, "NetworkAttachment") != "ci-1" {
		t.Fatal("NetworkAttachment id is not the target id")
	}
	stored := &v1alpha1.Subnet{}
	if err := StoreInput(stored, input); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadInput(stored)
	if err != nil || loaded["tenant"] != "tenant-a" {
		t.Fatal(loaded, err)
	}
	vars := WithLaunchKeys(loaded, map[string]any{"network_type": "evpn"})
	if vars["network_type"] != "evpn" || loaded["network_type"] != nil {
		t.Fatal("launch keys leaked into the stored input")
	}
	withStatus := WithResourceStatus(loaded, map[string]any{"l3Vni": 20001})
	if got := withStatus["resource"].(map[string]any); got["id"] != "g1" || !reflect.DeepEqual(got["status"], map[string]any{"l3Vni": 20001}) {
		t.Fatalf("resource %v", got)
	}
	if _, leaked := loaded["resource"].(map[string]any)["status"]; leaked {
		t.Fatal("the resource status leaked into the stored input")
	}
	if got := WithResourceStatus(loaded, nil); !reflect.DeepEqual(got, loaded) {
		t.Fatalf("an empty status changed the input: %v", got)
	}
}

func TestAcceptSubnetEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		supported bool
		reason    string
		invalid   bool
	}{
		{"older manager", `{}`, true, "", false},
		{"owner", `{"compute_instance_supported":true,"compute_instance_unsupported_reason":""}`, true, "", false},
		{"sibling", `{"compute_instance_supported":false,"compute_instance_unsupported_reason":"owner only"}`, false, "owner only", false},
		{"string boolean", `{"compute_instance_supported":"false"}`, false, "", true},
		{"null boolean", `{"compute_instance_supported":null}`, false, "", true},
		{"wrong reason type", `{"compute_instance_supported":false,"compute_instance_unsupported_reason":5}`, false, "", true},
		{"inconsistent reason", `{"compute_instance_supported":true,"compute_instance_unsupported_reason":"owner only"}`, false, "", true},
		{"unknown output", `{"unknown":true}`, false, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sn := &v1alpha1.Subnet{}
			err := AcceptSubnetEligibility(sn, result(t, tc.raw))
			if tc.invalid {
				if _, ok := errors.AsType[*RejectError](err); !ok {
					t.Fatalf("expected rejection, got %v", err)
				}
				if sn.Status.ComputeInstanceSupported != nil {
					t.Fatal("rejected output changed eligibility")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sn.Status.ComputeInstanceSupported == nil || *sn.Status.ComputeInstanceSupported != tc.supported || sn.Status.ComputeInstanceUnsupportedReason != tc.reason {
				t.Fatalf("incorrect eligibility: %+v", sn.Status)
			}
		})
	}
}
