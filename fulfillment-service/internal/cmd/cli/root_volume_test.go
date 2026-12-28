/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var _ = Describe("Volume CLI", func() {
	const listRPC = "/osac.public.v1.Volumes/List"
	const createRPC = "/osac.public.v1.Volumes/Create"
	const deleteRPC = "/osac.public.v1.Volumes/Delete"
	const first = `{"id":"vol-one","metadata":{"name":"first","project":"selected-project"},"spec":{"storageTier":"gold","sizeGib":"10"}}`

	DescribeTable("reads only the first page over the public API",
		func(args []string, expected string) {
			var calls atomic.Int32
			output, err := executeRootWithRPC(false, func(path string, request, response proto.Message) error {
				Expect(path).To(Equal(listRPC))
				fields := request.ProtoReflect().Descriptor().Fields()
				reflectRequest := request.ProtoReflect()
				offset := reflectRequest.Get(fields.ByName("offset")).Int()
				Expect(calls.Add(1)).To(Equal(int32(1)))
				Expect(offset).To(BeZero())
				filter := reflectRequest.Get(fields.ByName("filter")).String()
				Expect(filter).To(ContainSubstring(`this.metadata.tenant == "customer"`))
				Expect(filter).To(ContainSubstring(`this.metadata.project == "selected-project"`))
				Expect(filter).To(ContainSubstring(`this.spec.storage_tier == "gold"`))
				return protojson.Unmarshal([]byte(`{"items":[`+first+`],"size":1,"total":2}`), response)
			}, append(args, "--filter", `this.spec.storage_tier == "gold"`)...)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls.Load()).To(Equal(int32(1)))
			Expect(output).To(ContainSubstring("vol-one"))
			Expect(output).To(ContainSubstring(expected))
		},
		Entry("JSON output", []string{"get", "volumes", "-o", "json"}, `"storage_tier": "gold"`),
		Entry("default table output", []string{"get", "volumes"}, "SIZE (GiB)"),
	)

	It("renders the shared public Volume table with both owner kinds", func() {
		var calls atomic.Int32
		output, err := executeRootWithRPC(true, func(path string, _, response proto.Message) error {
			calls.Add(1)
			Expect(path).To(Equal(listRPC))
			return protojson.Unmarshal([]byte(`{
				"items":[
					{"id":"vol-vm","metadata":{"name":"data"},"spec":{"storageTier":"gold","sizeGib":"100",
						"accessMode":"VOLUME_ACCESS_MODE_READ_WRITE_ONCE","computeInstance":{"id":"ci-1"}},
						"status":{"state":"VOLUME_STATE_AVAILABLE"}},
					{"id":"vol-cluster","metadata":{"name":"shared","deletionTimestamp":"2026-01-01T00:00:00Z"},
						"spec":{"storageTier":"silver","sizeGib":"20","accessMode":"VOLUME_ACCESS_MODE_READ_WRITE_MANY",
							"cluster":{"id":"cluster-1"}},"status":{"state":"VOLUME_STATE_DELETING"}},
					{"id":"vol-unowned"}
				],"size":3,"total":3
			}`), response)
		}, "get", "osac.public.v1.Volume")
		Expect(err).NotTo(HaveOccurred())
		Expect(calls.Load()).To(Equal(int32(1)))
		Expect(output).To(MatchRegexp(`(?m)^ID +DELETING +NAME +STORAGE TIER +SIZE \(GiB\) +ACCESS MODE +STATE +OWNER$`))
		Expect(output).To(MatchRegexp(`(?m)^vol-vm +- +data +gold +100 +READ_WRITE_ONCE +AVAILABLE +COMPUTE_INSTANCE/ci-1$`))
		Expect(output).To(MatchRegexp(`(?m)^vol-cluster +Yes +shared +silver +20 +READ_WRITE_MANY +DELETING +CLUSTER/cluster-1$`))
		Expect(output).To(MatchRegexp(`(?m)^vol-unowned +- +- +- +- +UNSPECIFIED +UNSPECIFIED +-$`))
	})

	DescribeTable("resolves a named volume using public List",
		func(args []string, private bool, expected string) {
			var calls atomic.Int32
			output, err := executeRootWithRPC(private, func(path string, request, response proto.Message) error {
				calls.Add(1)
				Expect(path).To(Equal(listRPC))
				filter := request.ProtoReflect().Get(request.ProtoReflect().Descriptor().Fields().ByName("filter")).String()
				Expect(filter).To(ContainSubstring(`this.metadata.name in ["first"]`))
				return protojson.Unmarshal([]byte(`{"items":[`+first+`],"size":1,"total":1}`), response)
			}, args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls.Load()).To(Equal(int32(1)))
			Expect(output).To(ContainSubstring(expected))
		},
		Entry("short resource and YAML", []string{"get", "volume", "first", "-o", "yaml"}, false, "size_gib:"),
		Entry("public qualified resource and JSON", []string{"get", "osac.public.v1.Volume", "first", "-o", "json"}, true, `"size_gib": "10"`),
	)

	It("passes an explicitly empty get reference to the shared lookup", func() {
		var calls atomic.Int32
		output, err := executeRootWithRPC(false, func(path string, request, response proto.Message) error {
			calls.Add(1)
			Expect(path).To(Equal(listRPC))
			message := request.ProtoReflect()
			filter := message.Get(message.Descriptor().Fields().ByName("filter")).String()
			Expect(filter).To(ContainSubstring(`this.id in [""] || this.metadata.name in [""]`))
			return nil
		}, "get", "volume", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(calls.Load()).To(Equal(int32(1)))
		Expect(output).To(ContainSubstring("no objects matching"))
	})

	It("creates a public Volume from a manifest even when private types are enabled", func() {
		filename := filepath.Join(GinkgoT().TempDir(), "volume.yaml")
		Expect(os.WriteFile(filename, []byte(`
'@type': type.googleapis.com/osac.public.v1.Volume
metadata:
  name: data
spec:
  storage_tier: gold
  size_gib: 100
  access_mode: VOLUME_ACCESS_MODE_READ_WRITE_ONCE
`), 0600)).To(Succeed())

		var calls atomic.Int32
		output, err := executeRootWithRPC(true, func(path string, request, response proto.Message) error {
			calls.Add(1)
			Expect(path).To(Equal(createRPC))
			payload, err := protojson.Marshal(request)
			Expect(err).NotTo(HaveOccurred())
			Expect(payload).To(MatchJSON(`{"object":{
				"metadata":{"name":"data","tenant":"customer","project":"selected-project"},
				"spec":{"storageTier":"gold","sizeGib":"100","accessMode":"VOLUME_ACCESS_MODE_READ_WRITE_ONCE"}
			}}`))
			return protojson.Unmarshal([]byte(`{"object":{"id":"new-id","metadata":{"name":"data"}}}`), response)
		}, "create", "-f", filename)
		Expect(err).NotTo(HaveOccurred())
		Expect(calls.Load()).To(Equal(int32(1)))
		Expect(output).To(Equal("Created volume with name 'data' and identifier 'new-id'.\n"))
	})

	DescribeTable("deletes by resolved ID over the public API",
		func(args []string, private bool) {
			var calls atomic.Int32
			output, err := executeRootWithRPC(private, func(path string, request, response proto.Message) error {
				message := request.ProtoReflect()
				switch calls.Add(1) {
				case 1:
					Expect(path).To(Equal(listRPC))
					filter := message.Get(message.Descriptor().Fields().ByName("filter")).String()
					Expect(filter).To(ContainSubstring(`this.metadata.name in ["first"]`))
					Expect(filter).To(ContainSubstring(`this.metadata.tenant == "customer"`))
					Expect(filter).To(ContainSubstring(`this.metadata.project == "selected-project"`))
					return protojson.Unmarshal([]byte(`{"items":[`+first+`],"size":1,"total":1}`), response)
				default:
					Expect(path).To(Equal(deleteRPC))
					Expect(message.Get(message.Descriptor().Fields().ByName("id")).String()).To(Equal("vol-one"))
					return nil
				}
			}, args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls.Load()).To(Equal(int32(2)))
			Expect(output).To(Equal(fmt.Sprintf("Deleted %s 'vol-one'.\n", args[1])))
		},
		Entry("verb-first spelling", []string{"delete", "volumes", "first"}, false),
		Entry("public qualified resource", []string{"delete", "osac.public.v1.Volume", "first"}, true),
	)

	DescribeTable("keeps short names on the existing private API when enabled",
		func(args, expectedRPCs []string) {
			var calls atomic.Int32
			_, err := executeRootWithRPC(true, func(path string, _, response proto.Message) error {
				index := int(calls.Add(1) - 1)
				Expect(index).To(BeNumerically("<", len(expectedRPCs)))
				Expect(path).To(Equal(expectedRPCs[index]))
				if index == 0 {
					return protojson.Unmarshal([]byte(`{"items":[`+first+`],"size":1,"total":1}`), response)
				}
				return nil
			}, args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(int(calls.Load())).To(Equal(len(expectedRPCs)))
		},
		Entry("get", []string{"get", "volume", "first", "-o", "json"}, []string{"/osac.private.v1.Volumes/List"}),
		Entry("delete", []string{"delete", "volumes", "first"}, []string{"/osac.private.v1.Volumes/List", "/osac.private.v1.Volumes/Delete"}),
	)

	It("does not delete any objects if one reference in a batch is missing", func() {
		var calls atomic.Int32
		output, err := executeRootWithRPC(false, func(path string, _, response proto.Message) error {
			calls.Add(1)
			Expect(path).To(Equal(listRPC))
			return protojson.Unmarshal([]byte(`{"items":[`+first+`],"size":1,"total":1}`), response)
		}, "delete", "volume", "first", "missing")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("No objects of type 'volume' were found matching identifier or name 'missing'."))
		Expect(calls.Load()).To(Equal(int32(1)))
	})

	It("passes an explicitly empty delete reference to the shared lookup", func() {
		var calls atomic.Int32
		output, err := executeRootWithRPC(false, func(path string, request, _ proto.Message) error {
			calls.Add(1)
			Expect(path).To(Equal(listRPC))
			message := request.ProtoReflect()
			filter := message.Get(message.Descriptor().Fields().ByName("filter")).String()
			Expect(filter).To(ContainSubstring(`this.id in [""] || this.metadata.name in [""]`))
			return nil
		}, "delete", "volume", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("No objects of type 'volume' were found matching identifier or name ''."))
		Expect(calls.Load()).To(Equal(int32(1)))
	})

	It("rejects the removed top-level volumes command", func() {
		_, err := executeRootWithRPC(false, func(path string, _, _ proto.Message) error {
			Fail("unexpected RPC: " + path)
			return nil
		}, "volumes")
		Expect(err).To(MatchError(ContainSubstring(`unknown command "volumes"`)))
	})
})
