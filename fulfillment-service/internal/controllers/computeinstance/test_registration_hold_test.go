/*
Copyright (c) 2026 Red Hat, Inc.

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

package computeinstance

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Test registration hold", func() {
	var (
		ctx      context.Context
		now      time.Time
		lease    map[string]any
		object   *corev1.ConfigMap
		client   clnt.Client
		options  TestRegistrationHoldOptions
		instance *privatev1.ComputeInstance
	)

	encode := func(value map[string]any) string {
		data, err := json.Marshal(value)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	load := func() RegistrationHold {
		hold, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		return hold
	}
	change := func(edit func(map[string]any)) {
		current := &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		var document map[string]any
		Expect(json.Unmarshal([]byte(current.Data["lease.json"]), &document)).To(Succeed())
		edit(document)
		current.Data["lease.json"] = encode(document)
		Expect(client.Update(ctx, current)).To(Succeed())
	}
	read := func() map[string]any {
		current := &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		var document map[string]any
		Expect(json.Unmarshal([]byte(current.Data["lease.json"]), &document)).To(Succeed())
		return document
	}

	BeforeEach(func() {
		ctx = context.Background()
		now = time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC)
		lease = map[string]any{
			"version": 1, "runID": "run-a", "tenant": "tenant-a", "project": "",
			"vmName": "registration-run-a", "armedAt": now.Add(-time.Second).Format(time.RFC3339Nano),
			"expiresAt": now.Add(5 * time.Minute).Format(time.RFC3339Nano), "vmID": "", "released": false,
		}
		data := encode(lease)
		name, err := TestRegistrationHoldName(data)
		Expect(err).NotTo(HaveOccurred())
		object = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "test-a", Name: name, UID: types.UID("lease-a")},
			Data:       map[string]string{"lease.json": data, "unrelated": "preserved"},
		}
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(object).Build()
		options = TestRegistrationHoldOptions{Client: client, ConfigMap: clnt.ObjectKeyFromObject(object), UID: object.UID, Now: func() time.Time { return now }}
		instance = privatev1.ComputeInstance_builder{
			Id: "vm-a",
			Metadata: privatev1.Metadata_builder{
				Tenant: "tenant-a", Name: "registration-run-a", CreationTimestamp: timestamppb.New(now),
			}.Build(),
		}.Build()
	})

	It("durably binds one VM and preserves unrelated ConfigMap data", func() {
		hold := load()
		Expect(hold.Held(ctx, instance)).To(BeTrue())
		Expect(read()["vmID"]).To(Equal("vm-a"))
		Expect(hold.Held(ctx, instance)).To(BeTrue())
		Expect(load().Held(ctx, instance)).To(BeTrue())
		instance.SetId("vm-b")
		Expect(load().Held(ctx, instance)).To(BeFalse())
		current := &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		Expect(current.Data["unrelated"]).To(Equal("preserved"))
	})

	DescribeTable("does not bind a different parent", func(edit func(*privatev1.ComputeInstance)) {
		hold := load()
		edit(instance)
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		Expect(read()["vmID"]).To(BeEmpty())
	},
		Entry("tenant", func(i *privatev1.ComputeInstance) { i.GetMetadata().SetTenant("tenant-b") }),
		Entry("project", func(i *privatev1.ComputeInstance) { i.GetMetadata().SetProject("project-b") }),
		Entry("name", func(i *privatev1.ComputeInstance) { i.GetMetadata().SetName("another-run") }),
		Entry("empty ID", func(i *privatev1.ComputeInstance) { i.SetId("") }),
		Entry("missing timestamp", func(i *privatev1.ComputeInstance) { i.GetMetadata().ClearCreationTimestamp() }),
		Entry("created before arming", func(i *privatev1.ComputeInstance) {
			i.GetMetadata().SetCreationTimestamp(timestamppb.New(now.Add(-time.Minute)))
		}),
		Entry("created at expiry", func(i *privatev1.ComputeInstance) {
			i.GetMetadata().SetCreationTimestamp(timestamppb.New(now.Add(5 * time.Minute)))
		}),
		Entry("deleted parent", func(i *privatev1.ComputeInstance) { i.GetMetadata().SetDeletionTimestamp(timestamppb.New(now)) }),
	)

	It("does not access Kubernetes for an unrelated VM or after expiry", func() {
		reads := 0
		options.Client = fake.NewClientBuilder().WithScheme(client.Scheme()).WithObjects(object).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, target clnt.Object, opts ...clnt.GetOption) error {
				reads++
				Expect(reads).To(Equal(1))
				return c.Get(ctx, key, target, opts...)
			},
		}).Build()
		hold, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		instance.GetMetadata().SetTenant("other")
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		instance.GetMetadata().SetTenant("tenant-a")
		now = now.Add(5 * time.Minute)
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		Expect(reads).To(Equal(1))
	})

	It("releases without rebinding, including after restart", func() {
		hold := load()
		Expect(hold.Held(ctx, instance)).To(BeTrue())
		change(func(d map[string]any) { d["released"] = true })
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		Expect(load().Held(ctx, instance)).To(BeFalse())
	})

	It("does not renew expiry when the controller restarts", func() {
		Expect(load().Held(ctx, instance)).To(BeTrue())
		now = now.Add(5 * time.Minute)
		Expect(load().Held(ctx, instance)).To(BeFalse())
	})

	DescribeTable("finishes a changed immutable reservation even after restart", func(field string, value any) {
		hold := load()
		change(func(d map[string]any) { d[field] = value })
		_, err := hold.Held(ctx, instance)
		Expect(err).To(HaveOccurred())
		// A restart treats the mismatched document like a replaced lease: the
		// hold is permanently inactive instead of failing controller startup.
		restarted, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		held, err := restarted.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
	},
		Entry("tenant", "tenant", "tenant-b"),
		Entry("project", "project", "project-b"),
		Entry("name", "vmName", "other-vm"),
		Entry("run", "runID", "other-run"),
		Entry("deadline", "expiresAt", "2026-12-22T12:09:00Z"),
	)

	It("does not undo a concurrent release while claiming the VM", func() {
		updates := 0
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Update: func(ctx context.Context, c clnt.WithWatch, target clnt.Object, opts ...clnt.UpdateOption) error {
				updates++
				change(func(d map[string]any) { d["released"] = true })
				return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, target.GetName(), errors.New("conflict"))
			},
		})
		hold := load()
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		Expect(updates).To(Equal(1))
		Expect(read()["released"]).To(BeTrue())
		Expect(read()["vmID"]).To(BeEmpty())
	})

	It("allows only the winner of a concurrent binding", func() {
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Update: func(ctx context.Context, c clnt.WithWatch, target clnt.Object, opts ...clnt.UpdateOption) error {
				change(func(d map[string]any) { d["vmID"] = "vm-other" })
				return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, target.GetName(), errors.New("conflict"))
			},
		})
		Expect(load().Held(ctx, instance)).To(BeFalse())
		Expect(read()["vmID"]).To(Equal("vm-other"))
	})

	It("bounds persistent conflicts and does not acknowledge an uncommitted bind", func() {
		updates := 0
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Update: func(_ context.Context, _ clnt.WithWatch, target clnt.Object, _ ...clnt.UpdateOption) error {
				updates++
				return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, target.GetName(), errors.New("conflict"))
			},
		})
		held, err := load().Held(ctx, instance)
		Expect(err).To(HaveOccurred())
		Expect(held).To(BeFalse())
		Expect(updates).To(BeNumerically(">", 0))
		Expect(updates).To(BeNumerically("<=", 5))
		Expect(read()["vmID"]).To(BeEmpty())
	})

	It("stops holding when the lease expires during a binding retry", func() {
		clock := now
		options.Now = func() time.Time { return clock }
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Update: func(_ context.Context, _ clnt.WithWatch, target clnt.Object, _ ...clnt.UpdateOption) error {
				clock = now.Add(5 * time.Minute)
				return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, target.GetName(), errors.New("conflict"))
			},
		})
		hold := load()
		held, err := hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
		// The expired lease stays terminal even with a restored clock.
		clock = now
		held, err = hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
		Expect(read()["vmID"]).To(BeEmpty())
	})

	It("makes expiry terminal when a successful binding reaches the deadline", func() {
		clock := now
		options.Now = func() time.Time { return clock }
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Update: func(ctx context.Context, c clnt.WithWatch, target clnt.Object, opts ...clnt.UpdateOption) error {
				clock = now.Add(5 * time.Minute)
				return c.Update(ctx, target, opts...)
			},
		})
		hold := load()
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		Expect(read()["vmID"]).To(Equal("vm-a"))
		// The expired lease stays terminal even with a restored clock.
		clock = now
		Expect(hold.Held(ctx, instance)).To(BeFalse())
	})

	It("makes expiry terminal for an already-bound lease", func() {
		clock := now
		options.Now = func() time.Time { return clock }
		expired := false
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, target clnt.Object, opts ...clnt.GetOption) error {
				if expired {
					clock = now.Add(5 * time.Minute)
				}
				return c.Get(ctx, key, target, opts...)
			},
		})
		hold := load()
		Expect(hold.Held(ctx, instance)).To(BeTrue())
		expired = true
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		// The expired lease stays terminal even with a restored clock.
		expired = false
		clock = now
		Expect(hold.Held(ctx, instance)).To(BeFalse())
	})

	It("keeps a read error retryable without exposing client error details", func() {
		fail := false
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, target clnt.Object, opts ...clnt.GetOption) error {
				if fail {
					return errors.New("secret-fixture-detail")
				}
				return c.Get(ctx, key, target, opts...)
			},
		})
		hold := load()
		fail = true
		held, err := hold.Held(ctx, instance)
		Expect(held).To(BeFalse())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("secret-fixture-detail"))
		now = now.Add(5 * time.Minute)
		Expect(hold.Held(ctx, instance)).To(BeFalse())
	})

	It("treats a missing or replaced ConfigMap as terminal for that installation", func() {
		hold := load()
		Expect(client.Delete(ctx, object)).To(Succeed())
		Expect(hold.Held(ctx, instance)).To(BeFalse())
		object.ResourceVersion = ""
		object.UID = types.UID("replacement")
		Expect(client.Create(ctx, object)).To(Succeed())
		Expect(hold.Held(ctx, instance)).To(BeFalse())
	})

	It("rejects rebinding a lease that was already observed as bound", func() {
		hold := load()
		Expect(hold.Held(ctx, instance)).To(BeTrue())
		change(func(d map[string]any) { d["vmID"] = "vm-other" })
		held, err := hold.Held(ctx, instance)
		Expect(held).To(BeFalse())
		Expect(err).To(HaveOccurred())
	})

	It("does not acknowledge a failed or uncertain binding write", func() {
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Update: func(context.Context, clnt.WithWatch, clnt.Object, ...clnt.UpdateOption) error {
				return errors.New("secret-write-detail")
			},
		})
		held, err := load().Held(ctx, instance)
		Expect(held).To(BeFalse())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("secret-write-detail"))
		Expect(read()["vmID"]).To(BeEmpty())
	})

	It("rejects malformed runtime data but still expires at the original deadline", func() {
		hold := load()
		current := &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		current.Data["lease.json"] = "invalid"
		Expect(client.Update(ctx, current)).To(Succeed())
		_, err := hold.Held(ctx, instance)
		Expect(err).To(HaveOccurred())
		now = now.Add(5 * time.Minute)
		Expect(hold.Held(ctx, instance)).To(BeFalse())
	})

	It("does not hold using a replacement ConfigMap even before observing its deletion", func() {
		hold := load()
		Expect(client.Delete(ctx, object)).To(Succeed())
		object.ResourceVersion = ""
		object.UID = types.UID("replacement")
		Expect(client.Create(ctx, object)).To(Succeed())
		Expect(hold.Held(ctx, instance)).To(BeFalse())
	})

	It("finishes a replaced unbound ConfigMap after a controller restart", func() {
		Expect(load().Held(ctx, instance)).To(BeTrue())
		Expect(client.Delete(ctx, object)).To(Succeed())
		object.ResourceVersion = ""
		object.UID = types.UID("replacement")
		Expect(client.Create(ctx, object)).To(Succeed())
		hold, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		held, err := hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
		// The replaced lease stays terminal on every later reconciliation.
		held, err = hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
	})

	It("treats a missing lease as permanently inactive at startup", func() {
		Expect(client.Delete(ctx, object)).To(Succeed())
		hold, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		held, err := hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
	})

	It("recovers an unreadable startup lease and expires it at the bounded deadline", func() {
		failing := true
		options.Client = interceptor.NewClient(client.(clnt.WithWatch), interceptor.Funcs{
			Get: func(ctx context.Context, c clnt.WithWatch, key clnt.ObjectKey, target clnt.Object, opts ...clnt.GetOption) error {
				if failing {
					return errors.New("api-detail")
				}
				return c.Get(ctx, key, target, opts...)
			},
		})
		hold, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		_, err = hold.Held(ctx, instance)
		Expect(err).To(MatchError("cannot read test registration hold"))
		Expect(err.Error()).NotTo(ContainSubstring("api-detail"))
		// The lease becomes readable inside the recovery window: the hold
		// adopts it and gates the selected VM.
		failing = false
		held, err := hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeTrue())
		// A controller that restarts while the lease stays unreadable never
		// fails startup and expires the hold after the bounded deadline.
		failing = true
		hold, err = NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		now = now.Add(MaxTestRegistrationHoldLifetime)
		held, err = hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
		// The expired hold stays inactive even after the read recovers.
		failing = false
		held, err = hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
	})

	It("recovers a malformed startup lease and expires it at the bounded deadline", func() {
		current := &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		current.Data["lease.json"] = "invalid"
		Expect(client.Update(ctx, current)).To(Succeed())
		hold, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		_, err = hold.Held(ctx, instance)
		Expect(err).To(MatchError("invalid test registration hold document"))
		// The document is repaired inside the recovery window: the hold
		// adopts the lease and gates the selected VM.
		current = &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		current.Data["lease.json"] = encode(lease)
		Expect(client.Update(ctx, current)).To(Succeed())
		held, err := hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeTrue())
		// A controller that restarts while the document stays malformed
		// expires the hold after the bounded deadline.
		current = &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		current.Data["lease.json"] = "invalid"
		Expect(client.Update(ctx, current)).To(Succeed())
		hold, err = NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		now = now.Add(MaxTestRegistrationHoldLifetime)
		held, err = hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
		// The expired hold stays inactive even after the document is repaired.
		current = &corev1.ConfigMap{}
		Expect(client.Get(ctx, options.ConfigMap, current)).To(Succeed())
		current.Data["lease.json"] = encode(lease)
		Expect(client.Update(ctx, current)).To(Succeed())
		held, err = hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
	})

	It("adopts a future-armed lease once it arms", func() {
		now = now.Add(-time.Minute)
		hold, err := NewTestRegistrationHold(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		held, err := hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
		now = now.Add(time.Minute)
		held, err = hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeTrue())
	})

	DescribeTable("rejects malformed JSON documents", func(document string) {
		_, err := TestRegistrationHoldName(document)
		Expect(err).To(HaveOccurred())
	},
		Entry("invalid JSON", "invalid"),
		Entry("null", "null"),
		Entry("null required field", `{"version":null}`),
		Entry("wrong shape", `[]`),
		Entry("oversized", string(make([]byte, 8193))),
		Entry("duplicate exact key", `{"version":1,"runID":"run-a","tenant":"tenant-a","project":"","vmName":"registration-run-a","armedAt":"2026-12-22T11:59:59Z","expiresAt":"2026-12-22T12:05:00Z","vmID":"","vmID":"","released":false}`),
	)

	DescribeTable("rejects invalid setup documents", func(edit func(map[string]any)) {
		edit(lease)
		_, err := TestRegistrationHoldName(encode(lease))
		Expect(err).To(HaveOccurred())
	},
		Entry("unknown version", func(d map[string]any) { d["version"] = 2 }),
		Entry("missing run", func(d map[string]any) { delete(d, "runID") }),
		Entry("missing tenant", func(d map[string]any) { delete(d, "tenant") }),
		Entry("missing project", func(d map[string]any) { delete(d, "project") }),
		Entry("missing name", func(d map[string]any) { delete(d, "vmName") }),
		Entry("missing binding", func(d map[string]any) { delete(d, "vmID") }),
		Entry("missing release", func(d map[string]any) { delete(d, "released") }),
		Entry("unknown field", func(d map[string]any) { d["unexpected"] = "value" }),
		Entry("case-variant duplicate of a required field", func(d map[string]any) { d["VMID"] = "other" }),
		Entry("case-variant duplicate of the release flag", func(d map[string]any) { d["Released"] = true }),
		Entry("bad timestamp", func(d map[string]any) { d["armedAt"] = "invalid" }),
		Entry("non-UTC timestamp", func(d map[string]any) { d["armedAt"] = "2026-12-22T11:59:59+00:00" }),
		Entry("null release", func(d map[string]any) { d["released"] = nil }),
		Entry("wrong type", func(d map[string]any) { d["released"] = "false" }),
		Entry("zero lifetime", func(d map[string]any) { d["expiresAt"] = d["armedAt"] }),
		Entry("overlong lifetime", func(d map[string]any) { d["expiresAt"] = now.Add(time.Hour).Format(time.RFC3339Nano) }),
	)

	It("rejects absent dependencies", func() {
		missingClient := options
		missingClient.Client = nil
		_, err := NewTestRegistrationHold(ctx, missingClient)
		Expect(err).To(HaveOccurred())
		missingClock := options
		missingClock.Now = nil
		_, err = NewTestRegistrationHold(ctx, missingClock)
		Expect(err).To(HaveOccurred())
		missingUID := options
		missingUID.UID = ""
		_, err = NewTestRegistrationHold(ctx, missingUID)
		Expect(err).To(HaveOccurred())
	})

	It("finishes a lease whose name does not match its document", func() {
		object.Name = "unpinned"
		object.ResourceVersion = ""
		Expect(client.Create(ctx, object)).To(Succeed())
		unpinned := options
		unpinned.ConfigMap.Name = "unpinned"
		hold, err := NewTestRegistrationHold(ctx, unpinned)
		Expect(err).NotTo(HaveOccurred())
		held, err := hold.Held(ctx, instance)
		Expect(err).NotTo(HaveOccurred())
		Expect(held).To(BeFalse())
	})
})
