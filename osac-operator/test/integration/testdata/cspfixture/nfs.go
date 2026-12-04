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

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	nfsBackend         = "tls-backend"
	nfsPreparationName = "tls-tenant--" + nfsBackend
	nfsVolumeID        = "fixture-nfs-volume"
	nfsUsername        = "fixture-nfs-user"
	nfsEndpoint        = "vast.example.test"
)

var (
	nfsCredential        = newNFSFixtureCredential()
	nfsPreparationBundle = fmt.Sprintf(
		"schema_version: 1\nprovider: vast\nstorage_tenant: fixture-vast-tenant\n"+
			"credentials:\n  username: %s\n  password: %s\n"+
			"endpoints:\n  data: nfs.example.test\noptions:\n  root_export: /fixture\n  view_policy: fixture\n",
		nfsUsername, nfsCredential,
	)
)

func newNFSFixtureCredential() string {
	credential := make([]byte, 32)
	if _, err := rand.Read(credential); err != nil {
		panic("generate NFS fixture credential")
	}
	return hex.EncodeToString(credential)
}

func nfsCatalog() FixtureState {
	return FixtureState{
		Tiers:    []FixtureTier{{Name: "tls-tier", BackendID: nfsBackend, Protocol: "nfs"}},
		Backends: []FixtureBackend{{ID: nfsBackend, Name: nfsBackend, Provider: "vast", Endpoint: nfsEndpoint}},
	}
}

func nfsPreparation() *privatev1.Secret {
	return privatev1.Secret_builder{
		Id:       nfsPreparationName,
		Metadata: privatev1.Metadata_builder{Tenant: "system", Name: nfsPreparationName}.Build(),
		Type:     privatev1.SecretType_SECRET_TYPE_OPAQUE,
	}.Build()
}

func (a *secretsAdapter) List(
	ctx context.Context, req *privatev1.SecretsListRequest,
) (*privatev1.SecretsListResponse, error) {
	if !a.srv.nfsCSI {
		return a.UnimplementedSecretsServer.List(ctx, req)
	}
	filter := fmt.Sprintf(
		"this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.name == %q",
		"system", "", nfsPreparationName,
	)
	if req.GetFilter() != filter || req.GetLimit() != 2 {
		return nil, status.Error(codes.InvalidArgument, "expected exact bounded NFS preparation lookup")
	}
	return privatev1.SecretsListResponse_builder{Total: 1, Items: []*privatev1.Secret{nfsPreparation()}}.Build(), nil
}

type nfsCSIRecorder struct {
	csi.UnimplementedControllerServer
	srv *fixtureServer
}

func registerNFSCSI(server *grpc.Server, fixture *fixtureServer) {
	csi.RegisterControllerServer(server, &nfsCSIRecorder{srv: fixture})
}

func hasNFSPreparation(secrets map[string]string) bool {
	return secrets["username"] == nfsUsername && secrets["password"] == nfsCredential &&
		secrets["endpoint"] == nfsEndpoint && secrets["tenant"] == "fixture-vast-tenant"
}

func (r *nfsCSIRecorder) CreateVolume(
	_ context.Context, req *csi.CreateVolumeRequest,
) (*csi.CreateVolumeResponse, error) {
	r.srv.mu.Lock()
	r.srv.stats.CSICreateCalls++
	r.srv.mu.Unlock()
	if !hasNFSPreparation(req.GetSecrets()) || req.GetParameters()["vip_pool_fqdn"] != "nfs.example.test" {
		return nil, status.Error(codes.InvalidArgument, "unexpected synthetic NFS preparation")
	}
	return &csi.CreateVolumeResponse{Volume: &csi.Volume{VolumeId: nfsVolumeID}}, nil
}

func (r *nfsCSIRecorder) DeleteVolume(
	_ context.Context, req *csi.DeleteVolumeRequest,
) (*csi.DeleteVolumeResponse, error) {
	r.srv.mu.Lock()
	r.srv.stats.CSIDeleteCalls++
	r.srv.mu.Unlock()
	if req.GetVolumeId() != nfsVolumeID || !hasNFSPreparation(req.GetSecrets()) {
		return nil, status.Error(codes.InvalidArgument, "unexpected synthetic NFS deletion")
	}
	return &csi.DeleteVolumeResponse{}, nil
}
