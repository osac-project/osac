/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package validation

import (
	"buf.build/go/protovalidate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	annotations "google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("BareMetalInstance Secure Boot contract", func() {
	const enumName = protoreflect.Name("BareMetalInstanceSecureBootIntention")

	It("uses the same four-value enum in both API schemas", func() {
		for _, file := range []protoreflect.FileDescriptor{
			privatev1.File_osac_private_v1_baremetal_instance_type_proto,
			publicv1.File_osac_public_v1_baremetal_instance_type_proto,
		} {
			enum := file.Enums().ByName(enumName)
			Expect(enum).ToNot(BeNil())
			if enum == nil {
				continue
			}
			Expect(enum.Values().Len()).To(Equal(4))
			for number, name := range []protoreflect.Name{
				"BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED",
				"BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED",
				"BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED",
				"BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_REQUIRED",
			} {
				value := enum.Values().ByNumber(protoreflect.EnumNumber(number))
				Expect(value).ToNot(BeNil())
				Expect(value.Name()).To(Equal(name))
			}
		}
	})

	It("exposes intention and provider decision while keeping policy private", func() {
		privateSpec := (&privatev1.BareMetalInstanceSpec{}).ProtoReflect().Descriptor().Fields()
		publicSpec := (&publicv1.BareMetalInstanceSpec{}).ProtoReflect().Descriptor().Fields()
		for _, fields := range []protoreflect.FieldDescriptors{privateSpec, publicSpec} {
			intention := fields.ByName("secure_boot")
			Expect(intention).ToNot(BeNil())
			if intention == nil {
				continue
			}
			Expect(intention.Number()).To(Equal(protoreflect.FieldNumber(16)))
			Expect(intention.Kind()).To(Equal(protoreflect.EnumKind))
			Expect(intention.Enum().Name()).To(Equal(enumName))
			Expect(proto.GetExtension(intention.Options(), annotations.E_FieldBehavior)).To(
				ContainElement(annotations.FieldBehavior_IMMUTABLE))
		}

		policy := privateSpec.ByName("secure_boot_policy")
		Expect(policy).ToNot(BeNil())
		if policy != nil {
			Expect(policy.Number()).To(Equal(protoreflect.FieldNumber(17)))
			Expect(policy.Kind()).To(Equal(protoreflect.EnumKind))
			Expect(policy.Enum().Name()).To(Equal(enumName))
			Expect(policy.HasPresence()).To(BeTrue())
			Expect(proto.GetExtension(policy.Options(), annotations.E_FieldBehavior)).To(
				ContainElement(annotations.FieldBehavior_IMMUTABLE))
		}
		Expect(publicSpec.ByName("secure_boot_policy")).To(BeNil())

		for _, fields := range []protoreflect.FieldDescriptors{
			(&privatev1.BareMetalInstanceStatus{}).ProtoReflect().Descriptor().Fields(),
			(&publicv1.BareMetalInstanceStatus{}).ProtoReflect().Descriptor().Fields(),
		} {
			requested := fields.ByName("secure_boot_requested")
			Expect(requested).ToNot(BeNil())
			if requested == nil {
				continue
			}
			Expect(requested.Number()).To(Equal(protoreflect.FieldNumber(13)))
			Expect(requested.Kind()).To(Equal(protoreflect.BoolKind))
			Expect(requested.HasPresence()).To(BeTrue())
			Expect(proto.GetExtension(requested.Options(), annotations.E_FieldBehavior)).To(
				ContainElement(annotations.FieldBehavior_OUTPUT_ONLY))
		}
	})

	It("rejects undefined intentions in both API schemas", func() {
		for _, descriptor := range []protoreflect.MessageDescriptor{
			(&privatev1.BareMetalInstanceSpec{}).ProtoReflect().Descriptor(),
			(&publicv1.BareMetalInstanceSpec{}).ProtoReflect().Descriptor(),
		} {
			message := dynamicpb.NewMessage(descriptor)
			field := descriptor.Fields().ByName("secure_boot")
			Expect(field).ToNot(BeNil())
			if field == nil {
				continue
			}
			message.Set(field, protoreflect.ValueOfEnum(99))
			Expect(protovalidate.Validate(message)).To(MatchError(ContainSubstring("secure_boot")))
		}
	})

	It("allows an absent private policy but rejects an explicitly unspecified policy", func() {
		descriptor := (&privatev1.BareMetalInstanceSpec{}).ProtoReflect().Descriptor()
		policy := descriptor.Fields().ByName("secure_boot_policy")
		Expect(policy).ToNot(BeNil())
		if policy == nil {
			return
		}
		message := dynamicpb.NewMessage(descriptor)
		Expect(protovalidate.Validate(message)).To(Succeed())

		message.Set(policy, protoreflect.ValueOfEnum(0))
		Expect(protovalidate.Validate(message)).To(MatchError(ContainSubstring("secure_boot_policy")))

		message.Set(policy, protoreflect.ValueOfEnum(1))
		Expect(protovalidate.Validate(message)).To(Succeed())
	})

	It("does not meter Secure Boot fields", func() {
		for _, field := range []protoreflect.FieldDescriptor{
			(&privatev1.BareMetalInstanceSpec{}).ProtoReflect().Descriptor().Fields().ByName("secure_boot"),
			(&privatev1.BareMetalInstanceSpec{}).ProtoReflect().Descriptor().Fields().ByName("secure_boot_policy"),
			(&privatev1.BareMetalInstanceStatus{}).ProtoReflect().Descriptor().Fields().ByName("secure_boot_requested"),
		} {
			Expect(field).ToNot(BeNil())
			if field != nil {
				Expect(proto.HasExtension(field.Options(), privatev1.E_Metering)).To(BeFalse())
			}
		}
	})
})
