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
	const second = `{"id":"vol-two","metadata":{"name":"second","project":"selected-project"}}`

	DescribeTable("lists all pages over the public API",
		func(args []string, legacy bool) {
			var calls atomic.Int32
			output, err := executeRootWithRPC(legacy, func(path string, request, response proto.Message) error {
				Expect(path).To(Equal(listRPC))
				fields := request.ProtoReflect().Descriptor().Fields()
				reflectRequest := request.ProtoReflect()
				offset := reflectRequest.Get(fields.ByName("offset")).Int()
				Expect(offset).To(Equal(int64(calls.Add(1) - 1)))
				filter := reflectRequest.Get(fields.ByName("filter")).String()
				Expect(filter).To(ContainSubstring(`this.metadata.tenant == "customer"`))
				Expect(filter).To(ContainSubstring(`this.metadata.project == "selected-project"`))
				if !legacy {
					Expect(filter).To(ContainSubstring(`this.spec.storage_tier == "gold"`))
				}
				item := first
				if offset == 1 {
					item = second
				}
				return protojson.Unmarshal(fmt.Appendf(nil, `{"items":[%s],"size":1,"total":2}`, item), response)
			}, args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls.Load()).To(Equal(int32(2)))
			Expect(output).To(ContainSubstring("vol-one"))
			Expect(output).To(ContainSubstring("vol-two"))
			if legacy {
				Expect(output).To(ContainSubstring("SIZE (GiB)"))
			}
		},
		Entry("verb-first with filter and JSON output", []string{"get", "volumes", "-o", "json", "--filter", `this.spec.storage_tier == "gold"`}, false),
		Entry("legacy spelling and table", []string{"volumes", "list"}, true),
	)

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
		Entry("legacy single-volume view", []string{"volumes", "get", "first"}, true, "Storage Tier:"),
	)

	DescribeTable("creates a public Volume with flags, tenant and project",
		func(args []string, legacy bool) {
			var calls atomic.Int32
			output, err := executeRootWithRPC(true, func(path string, request, response proto.Message) error {
				calls.Add(1)
				Expect(path).To(Equal(createRPC))
				object := request.ProtoReflect().Get(request.ProtoReflect().Descriptor().Fields().ByName("object"))
				payload, err := protojson.Marshal(object.Message().Interface())
				Expect(err).NotTo(HaveOccurred())
				Expect(payload).To(MatchJSON(`{
					"metadata":{"name":"demo","tenant":"customer","project":"selected-project"},
					"spec":{"storageTier":"gold","sizeGib":"40","accessMode":"VOLUME_ACCESS_MODE_READ_WRITE_MANY"}
				}`))
				return protojson.Unmarshal([]byte(`{"object":{"id":"new-id","metadata":{"name":"demo"}}}`), response)
			}, args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(calls.Load()).To(Equal(int32(1)))
			if legacy {
				Expect(output).To(Equal("Created volume 'new-id'.\n"))
			} else {
				Expect(output).To(ContainSubstring("identifier 'new-id'"))
			}
		},
		Entry("verb-first with original flags", []string{"create", "volume", "-n", "demo", "--storage-tier", "gold", "--size-gib=40", "--access-mode", "rwx"}, false),
		Entry("legacy spelling", []string{"volumes", "create", "-n", "demo", "--storage-tier", "gold", "--size-gib=40", "--access-mode", "rwx"}, true),
	)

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
			Expect(output).To(Equal("Deleted volume 'vol-one'.\n"))
		},
		Entry("verb-first spelling", []string{"delete", "volumes", "first"}, false),
		Entry("public qualified resource", []string{"delete", "osac.public.v1.Volume", "first"}, true),
		Entry("legacy spelling", []string{"volumes", "delete", "first"}, true),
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
		_, err := executeRootWithRPC(false, func(path string, _, response proto.Message) error {
			calls.Add(1)
			Expect(path).To(Equal(listRPC))
			return protojson.Unmarshal([]byte(`{"items":[`+first+`],"size":1,"total":1}`), response)
		}, "delete", "volume", "first", "missing")
		Expect(err).To(MatchError(ContainSubstring("not found")))
		Expect(calls.Load()).To(Equal(int32(1)))
	})

	It("does not delete an ambiguous name split across list pages", func() {
		var calls atomic.Int32
		_, err := executeRootWithRPC(false, func(path string, request, response proto.Message) error {
			Expect(path).To(Equal(listRPC))
			message := request.ProtoReflect()
			offset := message.Get(message.Descriptor().Fields().ByName("offset")).Int()
			Expect(offset).To(Equal(int64(calls.Add(1) - 1)))
			id := fmt.Sprintf("vol-%d", offset)
			return protojson.Unmarshal(fmt.Appendf(nil, `{"items":[{"id":%q,"metadata":{"name":"first","project":"selected-project"}}],"size":1,"total":2}`, id), response)
		}, "delete", "volume", "first")
		Expect(err).To(MatchError(ContainSubstring("multiple volumes match")))
		Expect(calls.Load()).To(Equal(int32(2)))
	})

	It("does not delete when the total changes during a paged lookup", func() {
		var calls atomic.Int32
		_, err := executeRootWithRPC(false, func(path string, _, response proto.Message) error {
			Expect(path).To(Equal(listRPC))
			if calls.Add(1) == 1 {
				return protojson.Unmarshal([]byte(`{"items":[`+first+`],"size":1,"total":2}`), response)
			}
			return protojson.Unmarshal([]byte(`{"items":[],"size":0,"total":1}`), response)
		}, "delete", "volume", "first")
		Expect(err).To(MatchError(ContainSubstring("listing total changed")))
		Expect(calls.Load()).To(Equal(int32(2)))
	})

	DescribeTable("rejects invalid Volume arguments before calling the API",
		func(args []string, expected string) {
			_, err := executeRootWithRPC(false, func(path string, _, _ proto.Message) error {
				Fail("unexpected RPC: " + path)
				return nil
			}, args...)
			Expect(err).To(MatchError(ContainSubstring(expected)))
		},
		Entry("empty delete reference", []string{"delete", "volume", ""}, "volume name or ID must not be empty"),
		Entry("zero size", []string{"create", "volume", "--name", "demo", "--storage-tier", "gold", "--size-gib", "0"}, "size-gib must be greater than zero"),
		Entry("invalid mode", []string{"create", "volume", "--name", "demo", "--storage-tier", "gold", "--size-gib", "1", "--access-mode", "invalid"}, "invalid access-mode"),
	)

	It("does not register the removed volume update command", func() {
		_, err := executeRootWithRPC(false, func(path string, _, _ proto.Message) error {
			Fail("unexpected RPC: " + path)
			return nil
		}, "volumes", "update", "first")
		Expect(err).To(HaveOccurred())
	})
})
