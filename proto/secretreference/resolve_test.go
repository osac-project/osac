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

package secretreference

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type stubSecretsClient struct {
	listed  *privatev1.Secret
	fetched *privatev1.Secret
	listReq *privatev1.SecretsListRequest
	getReq  *privatev1.SecretsGetRequest
}

func (c *stubSecretsClient) List(_ context.Context, request *privatev1.SecretsListRequest, _ ...grpc.CallOption) (*privatev1.SecretsListResponse, error) {
	c.listReq = request
	items := []*privatev1.Secret{}
	if c.listed != nil {
		items = append(items, c.listed)
	}
	return privatev1.SecretsListResponse_builder{Size: int32(len(items)), Total: int32(len(items)), Items: items}.Build(), nil
}

func (c *stubSecretsClient) Get(_ context.Context, request *privatev1.SecretsGetRequest, _ ...grpc.CallOption) (*privatev1.SecretsGetResponse, error) {
	c.getReq = request
	return privatev1.SecretsGetResponse_builder{Object: c.fetched}.Build(), nil
}

func (*stubSecretsClient) Create(context.Context, *privatev1.SecretsCreateRequest, ...grpc.CallOption) (*privatev1.SecretsCreateResponse, error) {
	panic("unexpected Create")
}

func (*stubSecretsClient) Update(context.Context, *privatev1.SecretsUpdateRequest, ...grpc.CallOption) (*privatev1.SecretsUpdateResponse, error) {
	panic("unexpected Update")
}

func (*stubSecretsClient) Delete(context.Context, *privatev1.SecretsDeleteRequest, ...grpc.CallOption) (*privatev1.SecretsDeleteResponse, error) {
	panic("unexpected Delete")
}

func (*stubSecretsClient) Signal(context.Context, *privatev1.SecretsSignalRequest, ...grpc.CallOption) (*privatev1.SecretsSignalResponse, error) {
	panic("unexpected Signal")
}

func TestResolvePreservesSecretTypeAndData(t *testing.T) {
	for _, secretType := range []privatev1.SecretType{
		privatev1.SecretType_SECRET_TYPE_OPAQUE,
		privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
	} {
		t.Run(secretType.String(), func(t *testing.T) {
			listedSecret := privatev1.Secret_builder{
				Id: "secret-id",
				Metadata: privatev1.Metadata_builder{
					Tenant: "tenant-a", Project: "system.keys", Name: "deploy-key",
				}.Build(),
				Type: secretType,
			}.Build()
			fetchedSecret := privatev1.Secret_builder{
				Id: "secret-id",
				Metadata: privatev1.Metadata_builder{
					Tenant: "tenant-a", Project: "system.keys", Name: "deploy-key",
				}.Build(),
				Type: secretType,
				Data: map[string][]byte{"opaque": []byte("value"), "public_key": []byte("key-data")},
			}.Build()
			client := &stubSecretsClient{listed: listedSecret, fetched: fetchedSecret}
			reference := privatev1.SecretReference_builder{
				Id: "secret-id", Name: "deploy-key", Tenant: "tenant-a", Project: "system.keys",
			}.Build()

			resolved, err := Resolve(context.Background(), client, reference)
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			if resolved.GetType() != secretType {
				t.Fatalf("Resolve() type = %s, want %s", resolved.GetType(), secretType)
			}
			if string(resolved.GetData()["opaque"]) != "value" || string(resolved.GetData()["public_key"]) != "key-data" {
				t.Fatalf("Resolve() data = %v, want original secret data", resolved.GetData())
			}
			if client.getReq.GetId() != "secret-id" {
				t.Fatalf("Get() ID = %q, want secret-id", client.getReq.GetId())
			}
			if got, want := client.listReq.GetFilter(), `this.metadata.tenant == "tenant-a" && this.metadata.project == "system.keys" && this.metadata.name == "deploy-key"`; got != want {
				t.Fatalf("List() filter = %q, want %q", got, want)
			}
		})
	}
}

func TestResolveIDMetadataListsTheOwnerBeforeAnyGet(t *testing.T) {
	listedSecret := privatev1.Secret_builder{
		Id: "secret-id",
		Metadata: privatev1.Metadata_builder{
			Tenant: "tenant-a", Project: "storage", Name: "deploy-key",
		}.Build(),
		Data: map[string][]byte{"public_key": []byte("must not be returned")},
	}.Build()
	client := &stubSecretsClient{listed: listedSecret}

	resolved, err := ResolveIDMetadata(context.Background(), client, "secret-id", "tenant-a")
	if err != nil {
		t.Fatalf("ResolveIDMetadata() error = %v", err)
	}
	if resolved.GetId() != "secret-id" || resolved.GetMetadata().GetProject() != "storage" {
		t.Fatalf("ResolveIDMetadata() identity = %v, want Secret in tenant-a/storage", resolved)
	}
	if len(resolved.GetData()) != 0 {
		t.Fatalf("ResolveIDMetadata() returned Secret data: %v", resolved.GetData())
	}
	if client.getReq != nil {
		t.Fatalf("ResolveIDMetadata() unexpectedly fetched Secret data with Get(%q)", client.getReq.GetId())
	}
	if got, want := client.listReq.GetFilter(), `this.id == "secret-id" && this.metadata.tenant == "tenant-a"`; got != want {
		t.Fatalf("List() filter = %q, want %q", got, want)
	}
}
