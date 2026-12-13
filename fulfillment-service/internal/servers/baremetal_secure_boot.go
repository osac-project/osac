/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"fmt"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const incompatibleSecureBootDeclarations = "INCOMPATIBLE_SECURE_BOOT_DECLARATIONS"

func canonicalBareMetalSecureBootIntention(
	intention privatev1.BareMetalInstanceSecureBootIntention,
) privatev1.BareMetalInstanceSecureBootIntention {
	if intention == privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED {
		return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED
	}
	return intention
}

func resolveBareMetalSecureBootPolicy(
	intention privatev1.BareMetalInstanceSecureBootIntention,
	instanceType *privatev1.BareMetalInstanceType,
	diskImage *privatev1.DiskImage,
) (privatev1.BareMetalInstanceSecureBootIntention, error) {
	intention = canonicalBareMetalSecureBootIntention(intention)
	hardware := instanceType.GetSpec().GetHardware()
	hardwareSupported := hardware.HasUefiSecureBootSupported() && hardware.GetUefiSecureBootSupported()
	imageSpec := diskImage.GetSpec()
	imageCompatible := imageSpec.HasUefiSecureBootCompatible() && imageSpec.GetUefiSecureBootCompatible()

	switch intention {
	case privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED:
		return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED, nil
	case privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED:
		if hardwareSupported && imageCompatible {
			return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_PREFERRED, nil
		}
		return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_DISABLED, nil
	case privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_REQUIRED:
		if hardwareSupported && imageCompatible {
			return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_REQUIRED, nil
		}
		return secureBootDeclarationError(instanceType, diskImage, hardwareSupported, imageCompatible)
	default:
		return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED,
			grpcstatus.Errorf(codes.InvalidArgument, "invalid BareMetalInstance Secure Boot intention %q", intention)
	}
}

func secureBootDeclarationError(
	instanceType *privatev1.BareMetalInstanceType,
	diskImage *privatev1.DiskImage,
	hardwareSupported, imageCompatible bool,
) (privatev1.BareMetalInstanceSecureBootIntention, error) {
	violations := make([]*errdetails.BadRequest_FieldViolation, 0, 2)
	if !hardwareSupported {
		state := secureBootDeclarationState(instanceType.GetSpec().GetHardware().HasUefiSecureBootSupported())
		violations = append(violations, &errdetails.BadRequest_FieldViolation{
			Field: "spec.instance_type",
			Description: fmt.Sprintf(
				"BareMetalInstanceType %q UEFI Secure Boot support declaration is %s",
				instanceType.GetMetadata().GetName(), state,
			),
		})
	}
	if !imageCompatible {
		state := secureBootDeclarationState(diskImage.GetSpec().HasUefiSecureBootCompatible())
		violations = append(violations, &errdetails.BadRequest_FieldViolation{
			Field: "spec.disk_image",
			Description: fmt.Sprintf(
				"DiskImage %q UEFI Secure Boot compatibility declaration is %s",
				diskImage.GetMetadata().GetName(), state,
			),
		})
	}

	detailed, err := grpcstatus.New(codes.InvalidArgument, incompatibleSecureBootDeclarations).WithDetails(
		&errdetails.BadRequest{FieldViolations: violations},
	)
	if err != nil {
		return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED,
			grpcstatus.Errorf(codes.Internal, "failed to attach Secure Boot declaration validation details: %v", err)
	}
	return privatev1.BareMetalInstanceSecureBootIntention_BARE_METAL_INSTANCE_SECURE_BOOT_INTENTION_UNSPECIFIED,
		detailed.Err()
}

func secureBootDeclarationState(present bool) string {
	if present {
		return "explicitly false"
	}
	return "missing"
}
