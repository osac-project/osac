/*
Copyright (c) 2026 Red Hat Inc.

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

// Package secretreference resolves a full Secret reference through the private API.
package secretreference

import (
	"context"
	"fmt"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// SecretsReader is the private API surface needed to resolve a Secret.
// Keeping this read-only lets callers and tests provide narrow clients without
// implementing unrelated Secret mutations.
type SecretsReader interface {
	List(context.Context, *privatev1.SecretsListRequest, ...grpc.CallOption) (*privatev1.SecretsListResponse, error)
	Get(context.Context, *privatev1.SecretsGetRequest, ...grpc.CallOption) (*privatev1.SecretsGetResponse, error)
}

// Resolve looks up the Secret selected by a full reference and verifies its
// identity both before and after fetching its value. The caller supplies the
// tenant and project rules; this function enforces that the reference resolves
// to exactly that tenant, project, name, and ID.
func Resolve(
	ctx context.Context,
	client SecretsReader,
	reference *privatev1.SecretReference,
) (*privatev1.Secret, error) {
	if reference == nil || reference.GetName() == "" || reference.GetTenant() == "" {
		return nil, status.Error(codes.InvalidArgument,
			"Secret reference must include name, tenant, and project scope")
	}
	filter := fmt.Sprintf(
		"this.metadata.tenant == %s && this.metadata.project == %s && this.metadata.name == %s",
		strconv.Quote(reference.GetTenant()), strconv.Quote(reference.GetProject()), strconv.Quote(reference.GetName()),
	)
	listed, err := client.List(ctx, privatev1.SecretsListRequest_builder{Filter: &filter}.Build())
	if err != nil {
		return nil, err
	}
	if listed == nil || listed.GetSize() != 1 || listed.GetTotal() != 1 || len(listed.GetItems()) != 1 {
		return nil, status.Error(codes.NotFound, "Secret reference was not found in its selected scope")
	}
	listedSecret := listed.GetItems()[0]
	if listedSecret.GetId() == "" || !matchesIdentity(listedSecret, reference) {
		return nil, status.Error(codes.NotFound, "Secret reference was not found in its selected scope")
	}
	if reference.GetId() != "" && listedSecret.GetId() != reference.GetId() {
		return nil, status.Error(codes.InvalidArgument, "Secret reference ID and name do not match")
	}

	response, err := client.Get(ctx, privatev1.SecretsGetRequest_builder{Id: listedSecret.GetId()}.Build())
	if err != nil {
		return nil, err
	}
	if response == nil || !matchesIdentity(response.GetObject(), reference) || response.GetObject().GetId() != listedSecret.GetId() {
		return nil, status.Error(codes.NotFound, "Secret reference was not found in its selected scope")
	}
	return response.GetObject(), nil
}

// ResolveIDMetadata returns identity metadata for a Secret in the selected
// tenant without fetching its value. Callers must check its project before
// deciding whether the ID-only reference is eligible for a Get.
func ResolveIDMetadata(
	ctx context.Context,
	client SecretsReader,
	id string,
	tenant string,
) (*privatev1.Secret, error) {
	if id == "" || tenant == "" {
		return nil, status.Error(codes.InvalidArgument, "Secret ID and tenant are required for metadata lookup")
	}
	filter := fmt.Sprintf("this.id == %s && this.metadata.tenant == %s", strconv.Quote(id), strconv.Quote(tenant))
	listed, err := client.List(ctx, privatev1.SecretsListRequest_builder{Filter: &filter}.Build())
	if err != nil {
		return nil, err
	}
	if listed == nil || listed.GetSize() != 1 || listed.GetTotal() != 1 || len(listed.GetItems()) != 1 {
		return nil, status.Errorf(codes.NotFound, "Secret %q was not found in the selected tenant", id)
	}
	listedSecret := listed.GetItems()[0]
	if listedSecret == nil || listedSecret.GetId() != id || listedSecret.GetMetadata() == nil ||
		listedSecret.GetMetadata().GetTenant() != tenant {
		return nil, status.Errorf(codes.NotFound, "Secret %q was not found in the selected tenant", id)
	}
	metadata := listedSecret.GetMetadata()
	return privatev1.Secret_builder{
		Id: listedSecret.GetId(),
		Metadata: privatev1.Metadata_builder{
			Name: metadata.GetName(), Tenant: metadata.GetTenant(), Project: metadata.GetProject(),
		}.Build(),
	}.Build(), nil
}

func matchesIdentity(secret *privatev1.Secret, reference *privatev1.SecretReference) bool {
	if secret == nil || reference == nil || secret.GetMetadata() == nil {
		return false
	}
	metadata := secret.GetMetadata()
	return metadata.GetTenant() == reference.GetTenant() && metadata.GetProject() == reference.GetProject() &&
		metadata.GetName() == reference.GetName()
}
