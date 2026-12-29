/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/defaultnetworking"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// catalogItemFixtureSSHPublicKey is a valid public key for provisioning authentication.
const catalogItemFixtureSSHPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

// newTemplateID returns a unique template ID that the ClusterOrder and ComputeInstance CRDs
// accept as spec.templateID (^[a-zA-Z_][a-zA-Z0-9._]*$). The prefix must already match it.
func newTemplateID(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(uuid.New(), "-", "_")
}

func catalogItemUpdateMask(paths ...string) *fieldmaskpb.FieldMask {
	return &fieldmaskpb.FieldMask{Paths: paths}
}

func catalogItemParameterValue(value proto.Message) *anypb.Any {
	GinkgoHelper()
	result, err := anypb.New(value)
	Expect(err).NotTo(HaveOccurred())
	return result
}

func expectCatalogItemStatusCode(err error, expected codes.Code) {
	GinkgoHelper()
	Expect(err).To(HaveOccurred())
	Expect(status.Code(err)).To(Equal(expected), "unexpected gRPC error: %v", err)
}

func createCatalogItemProjectFixture(ctx context.Context, tenant string) string {
	GinkgoHelper()
	client := privatev1.NewProjectsClient(tool.InternalView().AdminConn())
	name := resourceFixtureName()
	result, err := client.Create(ctx, privatev1.ProjectsCreateRequest_builder{
		Object: privatev1.Project_builder{
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, e := client.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{Id: result.GetObject().GetId()}.Build())
		return e
	}, nil)
	return name
}

func createCatalogItemStorageTierFixture(ctx context.Context) string {
	return createCatalogItemStorageTierFixtureForProvider(ctx, "vast")
}

func createCatalogItemStorageTierFixtureForProvider(ctx context.Context, provider string) string {
	return createCatalogItemStorageTierFixtureForBackend(ctx, provider, false)
}

func createCatalogItemStorageTierFixtureForBackend(ctx context.Context, provider string, cspManaged bool) string {
	GinkgoHelper()
	backends := privatev1.NewStorageBackendsClient(tool.InternalView().AdminConn())
	backend, err := backends.Create(ctx, privatev1.StorageBackendsCreateRequest_builder{
		Object: privatev1.StorageBackend_builder{
			Metadata: resourceFixtureMetadata("shared", ""),
			Spec: privatev1.StorageBackendSpec_builder{
				Provider:   provider,
				CspManaged: cspManaged,
				Endpoint:   "https://storage.example.com",
				Credentials: privatev1.StorageBackendCredentials_builder{
					Username: "integration-test",
					Password: tool.secret,
				}.Build(),
			}.Build(),
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	backendID := backend.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := backends.Delete(ctx, privatev1.StorageBackendsDeleteRequest_builder{Id: backendID}.Build())
		return err
	}, nil)
	client := privatev1.NewStorageTiersClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.StorageTiersCreateRequest_builder{
		Object: privatev1.StorageTier_builder{
			Metadata: resourceFixtureMetadata("shared", ""),
			Spec: privatev1.StorageTierSpec_builder{
				Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK,
				Backends: []*privatev1.BackendAssociation{
					privatev1.BackendAssociation_builder{BackendId: backendID}.Build(),
				},
			}.Build(),
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.StorageTiersDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return id
}

func getOrCreateTenantDefaultNetworkClassFixture(ctx context.Context) (string, bool) {
	GinkgoHelper()
	classes := privatev1.NewNetworkClassesClient(tool.InternalView().AdminConn())
	listed, err := classes.List(ctx, privatev1.NetworkClassesListRequest_builder{
		Filter: new("!has(this.metadata.deletion_timestamp)"),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	if items := listed.GetItems(); len(items) > 0 {
		Expect(items[0].GetFabricManager()).NotTo(BeEmpty(), "tenant default networking requires a fabric-backed NetworkClass")
		classID := items[0].GetId()
		ensureNetworkClassFixtureReady(ctx, classes, classID)
		return classID, false
	}

	classID := createNetworkClassFixtureWithoutCleanup(ctx)
	// The NetworkClass is the installer's deployment singleton: the fixture never deletes it.
	expectNetworkClassStatus(
		ctx,
		classes,
		classID,
		privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY,
		hubId,
		"",
	)
	return classID, false
}

func createCatalogItemPullSecretFixture(ctx context.Context, tenant string) string {
	GinkgoHelper()
	return createCatalogItemSecretFixture(ctx, tenant, privatev1.SecretType_SECRET_TYPE_PULL_SECRET,
		map[string][]byte{".dockerconfigjson": []byte(dockerConfigJSON)})
}

func createCatalogItemUserDataSecretFixture(ctx context.Context, tenant string) string {
	GinkgoHelper()
	return createCatalogItemSecretFixture(ctx, tenant, privatev1.SecretType_SECRET_TYPE_USER_DATA,
		map[string][]byte{"userdata": []byte("#cloud-config\n")})
}

func createCatalogItemSSHKeySecretFixture(ctx context.Context, tenant string) string {
	GinkgoHelper()
	return createCatalogItemSecretFixture(ctx, tenant, privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
		map[string][]byte{"public_key": []byte(catalogItemFixtureSSHPublicKey)})
}

func createCatalogItemSystemSSHKeySecretFixture(ctx context.Context, tenant string) string {
	GinkgoHelper()
	client := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
	name := resourceFixtureName()
	response, err := client.Create(ctx, privatev1.SecretsCreateRequest_builder{
		Object: privatev1.Secret_builder{
			Metadata: privatev1.Metadata_builder{
				Name: name, Tenant: tenant, Project: auth.SystemProjectName,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte(catalogItemFixtureSSHPublicKey)},
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return id
}

// createCatalogItemSSHKeySecretNameFixture registers an SSH-key Secret and
// returns its name, for CLI paths that select the key by name.
func createCatalogItemSSHKeySecretNameFixture(ctx context.Context, tenant string) string {
	GinkgoHelper()
	client := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
	name := resourceFixtureName()
	response, err := client.Create(ctx, privatev1.SecretsCreateRequest_builder{
		Object: privatev1.Secret_builder{
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data:     map[string][]byte{"public_key": []byte(catalogItemFixtureSSHPublicKey)},
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return name
}

func createCatalogItemSecretFixture(ctx context.Context, tenant string, secretType privatev1.SecretType, data map[string][]byte) string {
	GinkgoHelper()
	client := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.SecretsCreateRequest_builder{
		Object: privatev1.Secret_builder{
			Metadata: resourceFixtureMetadata(tenant, ""),
			Type:     secretType,
			Data:     data,
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return id
}

func computeInstanceCatalogItemParameterDefinitions() []*privatev1.ComputeInstanceTemplateParameterDefinition {
	return []*privatev1.ComputeInstanceTemplateParameterDefinition{
		privatev1.ComputeInstanceTemplateParameterDefinition_builder{Name: "enabled", Type: "type.googleapis.com/google.protobuf.BoolValue", Required: true}.Build(),
		privatev1.ComputeInstanceTemplateParameterDefinition_builder{Name: "size", Type: "type.googleapis.com/google.protobuf.Int32Value", Default: catalogItemParameterValue(wrapperspb.Int32(10))}.Build(),
		privatev1.ComputeInstanceTemplateParameterDefinition_builder{
			Name:    "ordinary",
			Type:    "type.googleapis.com/google.protobuf.StringValue",
			Default: catalogItemParameterValue(wrapperspb.String("template")),
		}.Build(),
	}
}

func catalogItemParameterPolicies() map[string]*publicv1.TemplateParameterPolicy {
	return map[string]*publicv1.TemplateParameterPolicy{
		"enabled": publicv1.TemplateParameterPolicy_builder{Locked: catalogItemParameterValue(wrapperspb.Bool(false))}.Build(),
		"size": publicv1.TemplateParameterPolicy_builder{
			Editable: publicv1.EditableTemplateParameter_builder{DefaultValue: catalogItemParameterValue(wrapperspb.Int32(20))}.Build(),
		}.Build(),
	}
}

// Keycloak break-glass administration does not imply OSAC tenant-admin permissions.
// Create the RoleBinding before logging in so the public API exercises genuine tenant scope.
func createCatalogItemTenantAdminFixture(ctx context.Context) (string, *grpc.ClientConn) {
	identity := createCatalogItemTenantAdminIdentityFixture(ctx)
	return identity.TenantID, identity.Conn
}

func createCatalogItemTenantAdminIdentityFixture(ctx context.Context) metadataTestIdentity {
	GinkgoHelper()
	tenants := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
	name := resourceFixtureName()
	created, err := tenants.Create(ctx, privatev1.TenantsCreateRequest_builder{
		Object: privatev1.Tenant_builder{Metadata: privatev1.Metadata_builder{Name: name}.Build()}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := created.GetObject().GetId()
	DeferCleanup(func(ctx context.Context) {
		deleteTenantUsers(ctx, name)
		deleteTenant(ctx, tenants, privatev1.NewProjectsClient(tool.InternalView().AdminConn()), id, name)
	})

	_, err = tenants.Signal(ctx, privatev1.TenantsSignalRequest_builder{Id: id}.Build())
	Expect(err).NotTo(HaveOccurred())
	waitForTenantSynced(ctx, tenants, id)
	Expect(tool.ensureUserRole(ctx, tool.InternalView().AdminConn(),
		name, name+"-osac-break-glass", "tenant-admin")).To(Succeed())

	_, token := loginAsBreakGlass(ctx, tenants, name, id)
	publicConn, err := tool.makeGrpcConn(externalServiceAddr, token)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(publicConn.Close)
	testBreakGlassUsername := fmt.Sprintf("%s-osac-break-glass", name)
	testBreakGlassPassword := "test-break-glass-pass-123!"
	httpClient := tool.makeHttpClient(externalServiceAddr, token)
	DeferCleanup(func() { httpClient.CloseIdleConnections() })
	return metadataTestIdentity{
		Conn:       publicConn,
		HTTPClient: httpClient,
		TenantID:   name,
		Username:   testBreakGlassUsername,
		Password:   testBreakGlassPassword,
	}
}

func createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx context.Context, parameters []*privatev1.ComputeInstanceTemplateParameterDefinition) string {
	GinkgoHelper()
	image := createDiskImageFixture(ctx, "shared", resourceFixtureName())
	return createComputeInstanceBootDiskTemplateFixture(ctx, image.GetId(), 30, parameters)
}

func createComputeInstanceBootDiskTemplateFixture(ctx context.Context, imageID string, sizeGiB int32, parameters []*privatev1.ComputeInstanceTemplateParameterDefinition) string {
	GinkgoHelper()
	instanceType := createComputeInstanceTypeFixture(ctx)
	tier := createCatalogItemStorageTierFixture(ctx)
	return createComputeInstanceTemplateFixture(ctx, privatev1.ComputeInstanceTemplateSpecDefaults_builder{
		InstanceType: privatev1.InstanceTypeReference_builder{Id: instanceType, Tenant: "shared"}.Build(),
		DiskImage:    privatev1.DiskImageReference_builder{Id: imageID, Tenant: "shared"}.Build(),
		BootDisk: privatev1.ComputeInstanceDisk_builder{
			SizeGib:     &sizeGiB,
			StorageTier: privatev1.StorageTierReference_builder{Id: tier}.Build(),
		}.Build(),
		RunStrategy: new(privatev1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS),
	}.Build(), parameters)
}

func registerBootVolumeImageFixture(ctx context.Context, minimum *int32) *publicv1.DiskImage {
	GinkgoHelper()
	client := publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
	image := publicDiskImageFixtureObject(resourceFixtureName(), "shared")
	if minimum != nil {
		image.GetSpec().SetMinimumBootVolumeSizeGib(*minimum)
	}
	response, err := client.Create(ctx, publicv1.DiskImagesCreateRequest_builder{Object: image}.Build())
	Expect(err).NotTo(HaveOccurred())
	image = response.GetObject()
	Expect(image.GetId()).NotTo(BeEmpty())
	deferPublicDiskImageDeletion(client, image.GetId())
	return image
}

func createCatalogItemClusterTemplateFixture(ctx context.Context, defaults *privatev1.ClusterTemplateSpecDefaults, parameters []*privatev1.ClusterTemplateParameterDefinition, tenants ...string) string {
	GinkgoHelper()
	tenant := auth.SharedTenant
	if len(tenants) > 0 {
		tenant = tenants[0]
	}
	client := privatev1.NewClusterTemplatesClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
		Object: privatev1.ClusterTemplate_builder{
			Id:           "catalog_item_cluster_" + uuid.New()[24:],
			Metadata:     resourceFixtureMetadata(tenant, ""),
			Title:        "Catalog item integration Template",
			SpecDefaults: defaults,
			Parameters:   parameters,
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.ClusterTemplatesDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return id
}

func createCatalogItemBareMetalInstanceTemplateFixture(ctx context.Context, defaults *privatev1.BareMetalInstanceTemplateSpecDefaults, parameters []*privatev1.BareMetalInstanceTemplateParameterDefinition, instanceType ...string) string {
	GinkgoHelper()
	client := privatev1.NewBareMetalInstanceTemplatesClient(tool.InternalView().AdminConn())
	object := privatev1.BareMetalInstanceTemplate_builder{
		Id:           "catalog_item_bare_metal_instance_" + uuid.New()[24:],
		Metadata:     resourceFixtureMetadata("shared", ""),
		Title:        "Catalog item integration Template",
		SpecDefaults: defaults,
		Parameters:   parameters,
	}
	if len(instanceType) > 0 && instanceType[0] != "" {
		object.InstanceType = privatev1.BareMetalInstanceTypeReference_builder{
			Id: instanceType[0], Tenant: "shared",
		}.Build()
	}
	response, err := client.Create(ctx, privatev1.BareMetalInstanceTemplatesCreateRequest_builder{
		Object: object.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.BareMetalInstanceTemplatesDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return id
}

func createCatalogItemBareMetalInstanceTypeFixture(ctx context.Context, _ string, architecture ...string) string {
	cpu := "amd64"
	if len(architecture) > 0 {
		cpu = architecture[0]
	}
	GinkgoHelper()
	client := privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.BareMetalInstanceTypesCreateRequest_builder{
		Object: privatev1.BareMetalInstanceType_builder{
			Metadata: resourceFixtureMetadata(auth.SharedTenant, ""),
			Spec: privatev1.BareMetalInstanceTypeSpec_builder{
				Hardware: privatev1.BareMetalHardwareSpec_builder{
					Cpu:    privatev1.BareMetalCPUSpec_builder{Cores: 4, Architecture: cpu, ThreadsPerCore: 2}.Build(),
					Memory: privatev1.BareMetalMemorySpec_builder{TotalGb: 16}.Build(),
					NetworkPorts: []*privatev1.BareMetalNetworkPortSpec{
						privatev1.BareMetalNetworkPortSpec_builder{
							Name:  "data-0",
							Role:  "fabric",
							Type:  "Ethernet",
							Speed: "25Gbps",
						}.Build(),
					},
				}.Build(),
				HostLabelSelector: privatev1.BareMetalLabelSelector_builder{MatchLabels: map[string]string{"osac.openshift.io/host-type": "compute"}}.Build(),
				Description:       "Catalog item integration hardware",
			}.Build(),
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.BareMetalInstanceTypesDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return id
}

func createCatalogItemClusterVersionFixture(ctx context.Context, version string) string {
	GinkgoHelper()
	image := createDiskImageFixture(ctx, "shared", resourceFixtureName())
	client := privatev1.NewClusterVersionsClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.ClusterVersionsCreateRequest_builder{
		Object: privatev1.ClusterVersion_builder{
			Metadata: resourceFixtureMetadata("shared", ""),
			Spec: privatev1.ClusterVersionSpec_builder{
				Version: version, Image: "quay.io/openshift-release-dev/ocp-release:" + version + "-multi",
				DiskImage: privatev1.DiskImageReference_builder{Id: image.GetId(), Tenant: "shared"}.Build(),
			}.Build(),
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	id := response.GetObject().GetId()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.ClusterVersionsDeleteRequest_builder{Id: id}.Build())
		return err
	}, nil)
	return id
}

func createCatalogItemAddOnOperatorFixture(ctx context.Context, name string) *privatev1.AddOnOperator {
	GinkgoHelper()
	client := privatev1.NewAddOnOperatorsClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.AddOnOperatorsCreateRequest_builder{
		Object: privatev1.AddOnOperator_builder{
			Metadata:  resourceFixtureMetadata("shared", ""),
			Title:     name,
			Published: new(true),
		}.Build(),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	object := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.AddOnOperatorsDeleteRequest_builder{Id: object.GetId()}.Build())
		return err
	}, nil)
	return object
}

func createComputeInstanceCatalogItemFixture(ctx context.Context, conn *grpc.ClientConn, object *publicv1.ComputeInstanceCatalogItem) *publicv1.ComputeInstanceCatalogItem {
	GinkgoHelper()
	client := publicv1.NewComputeInstanceCatalogItemsClient(conn)
	response, err := client.Create(ctx, publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{Object: object}.Build())
	Expect(err).NotTo(HaveOccurred())
	result := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, publicv1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: result.GetId()}.Build())
		return err
	}, nil)
	return result
}

func createClusterCatalogItemFixture(ctx context.Context, conn *grpc.ClientConn, object *publicv1.ClusterCatalogItem) *publicv1.ClusterCatalogItem {
	GinkgoHelper()
	client := publicv1.NewClusterCatalogItemsClient(conn)
	response, err := client.Create(ctx, publicv1.ClusterCatalogItemsCreateRequest_builder{Object: object}.Build())
	Expect(err).NotTo(HaveOccurred())
	result := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, publicv1.ClusterCatalogItemsDeleteRequest_builder{Id: result.GetId()}.Build())
		return err
	}, nil)
	return result
}

func createBareMetalInstanceCatalogItemFixture(ctx context.Context, conn *grpc.ClientConn, object *publicv1.BareMetalInstanceCatalogItem) *publicv1.BareMetalInstanceCatalogItem {
	GinkgoHelper()
	client := publicv1.NewBareMetalInstanceCatalogItemsClient(conn)
	response, err := client.Create(ctx, publicv1.BareMetalInstanceCatalogItemsCreateRequest_builder{Object: object}.Build())
	Expect(err).NotTo(HaveOccurred())
	result := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, publicv1.BareMetalInstanceCatalogItemsDeleteRequest_builder{Id: result.GetId()}.Build())
		return err
	}, nil)
	return result
}

func copyPublicCatalogItemToPrivate(publicObject, privateObject proto.Message) {
	GinkgoHelper()
	encoded, err := protojson.Marshal(publicObject)
	Expect(err).NotTo(HaveOccurred())
	Expect((protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(encoded, privateObject)).To(Succeed())
}

func createPrivateComputeInstanceCatalogItemFixture(ctx context.Context, publicObject *publicv1.ComputeInstanceCatalogItem) *privatev1.ComputeInstanceCatalogItem {
	GinkgoHelper()
	object := &privatev1.ComputeInstanceCatalogItem{}
	copyPublicCatalogItemToPrivate(publicObject, object)
	client := privatev1.NewComputeInstanceCatalogItemsClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{Object: object}.Build())
	Expect(err).NotTo(HaveOccurred())
	result := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.ComputeInstanceCatalogItemsDeleteRequest_builder{Id: result.GetId()}.Build())
		return err
	}, nil)
	return result
}

func createPrivateClusterCatalogItemFixture(ctx context.Context, publicObject *publicv1.ClusterCatalogItem) *privatev1.ClusterCatalogItem {
	GinkgoHelper()
	object := &privatev1.ClusterCatalogItem{}
	copyPublicCatalogItemToPrivate(publicObject, object)
	client := privatev1.NewClusterCatalogItemsClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.ClusterCatalogItemsCreateRequest_builder{Object: object}.Build())
	Expect(err).NotTo(HaveOccurred())
	result := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.ClusterCatalogItemsDeleteRequest_builder{Id: result.GetId()}.Build())
		return err
	}, nil)
	return result
}

func createPrivateBareMetalInstanceCatalogItemFixture(ctx context.Context, publicObject *publicv1.BareMetalInstanceCatalogItem) *privatev1.BareMetalInstanceCatalogItem {
	GinkgoHelper()
	object := &privatev1.BareMetalInstanceCatalogItem{}
	copyPublicCatalogItemToPrivate(publicObject, object)
	client := privatev1.NewBareMetalInstanceCatalogItemsClient(tool.InternalView().AdminConn())
	response, err := client.Create(ctx, privatev1.BareMetalInstanceCatalogItemsCreateRequest_builder{Object: object}.Build())
	Expect(err).NotTo(HaveOccurred())
	result := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, privatev1.BareMetalInstanceCatalogItemsDeleteRequest_builder{Id: result.GetId()}.Build())
		return err
	}, nil)
	return result
}

func createComputeInstanceFixture(ctx context.Context, conn *grpc.ClientConn, spec *publicv1.ComputeInstanceSpec) (*publicv1.ComputeInstance, error) {
	GinkgoHelper()
	client := publicv1.NewComputeInstancesClient(conn)
	response, err := client.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{
		Object: publicv1.ComputeInstance_builder{
			Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
			Spec:     spec,
		}.Build(),
	}.Build())
	if err != nil {
		return nil, err
	}
	result := response.GetObject()
	deferComputeInstanceDeletion(result.GetId(), conn)
	return result, nil
}

func deferComputeInstanceDeletion(id string, conn *grpc.ClientConn) {
	GinkgoHelper()
	client := publicv1.NewComputeInstancesClient(conn)
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, publicv1.ComputeInstancesDeleteRequest_builder{Id: id}.Build())
		return err
	}, resourceDeletionProbe(func(ctx context.Context) error {
		_, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		return err
	}, func(ctx context.Context) error {
		_, err := privatev1.NewComputeInstancesClient(tool.InternalView().AdminConn()).Signal(ctx, privatev1.ComputeInstancesSignalRequest_builder{Id: id}.Build())
		return err
	}))
}

func createClusterFixture(ctx context.Context, conn *grpc.ClientConn, spec *publicv1.ClusterSpec) (*publicv1.Cluster, error) {
	GinkgoHelper()
	client := publicv1.NewClustersClient(conn)
	response, err := client.Create(ctx, publicv1.ClustersCreateRequest_builder{
		Object: publicv1.Cluster_builder{
			Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
			Spec:     spec,
		}.Build(),
	}.Build())
	if err != nil {
		return nil, err
	}
	result := response.GetObject()
	deferClusterDeletion(result.GetId(), conn)
	return result, nil
}

func deferClusterDeletion(id string, conn *grpc.ClientConn) {
	GinkgoHelper()
	client := publicv1.NewClustersClient(conn)
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, publicv1.ClustersDeleteRequest_builder{Id: id}.Build())
		return err
	}, resourceDeletionProbe(func(ctx context.Context) error {
		_, err := client.Get(ctx, publicv1.ClustersGetRequest_builder{Id: id}.Build())
		return err
	}, func(ctx context.Context) error {
		_, err := privatev1.NewClustersClient(tool.InternalView().AdminConn()).Signal(ctx, privatev1.ClustersSignalRequest_builder{Id: id}.Build())
		return err
	}))
}

func createBareMetalInstanceFixture(ctx context.Context, conn *grpc.ClientConn, spec *publicv1.BareMetalInstanceSpec) (*publicv1.BareMetalInstance, error) {
	GinkgoHelper()
	client := publicv1.NewBareMetalInstancesClient(conn)
	response, err := client.Create(ctx, publicv1.BareMetalInstancesCreateRequest_builder{
		Object: publicv1.BareMetalInstance_builder{
			Metadata: publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
			Spec:     spec,
		}.Build(),
	}.Build())
	if err != nil {
		return nil, err
	}
	result := response.GetObject()
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := client.Delete(ctx, publicv1.BareMetalInstancesDeleteRequest_builder{Id: result.GetId()}.Build())
		return err
	}, resourceDeletionProbe(func(ctx context.Context) error {
		_, err := client.Get(ctx, publicv1.BareMetalInstancesGetRequest_builder{Id: result.GetId()}.Build())
		return err
	}, func(ctx context.Context) error {
		_, err := privatev1.NewBareMetalInstancesClient(tool.InternalView().AdminConn()).Signal(ctx, privatev1.BareMetalInstancesSignalRequest_builder{Id: result.GetId()}.Build())
		return err
	}))
	return result, nil
}

func clusterCatalogItemParameterDefinitions() []*privatev1.ClusterTemplateParameterDefinition {
	result := []*privatev1.ClusterTemplateParameterDefinition{}
	for _, p := range computeInstanceCatalogItemParameterDefinitions() {
		result = append(result, privatev1.ClusterTemplateParameterDefinition_builder{Name: p.GetName(), Type: p.GetType(), Default: p.GetDefault(), Required: p.GetRequired()}.Build())
	}
	return result
}

func bareMetalInstanceCatalogItemParameterDefinitions() []*privatev1.BareMetalInstanceTemplateParameterDefinition {
	result := []*privatev1.BareMetalInstanceTemplateParameterDefinition{}
	for _, p := range computeInstanceCatalogItemParameterDefinitions() {
		result = append(result, privatev1.BareMetalInstanceTemplateParameterDefinition_builder{Name: p.GetName(), Type: p.GetType(), Default: p.GetDefault(), Required: p.GetRequired()}.Build())
	}
	return result
}

func setCatalogItemSubnetFixtureState(ctx context.Context, id string, state privatev1.SubnetState) {
	GinkgoHelper()
	client := privatev1.NewSubnetsClient(tool.InternalView().AdminConn())
	current, err := client.Get(ctx, privatev1.SubnetsGetRequest_builder{Id: id}.Build())
	Expect(err).NotTo(HaveOccurred())
	current.GetObject().GetStatus().SetState(state)
	_, err = client.Update(ctx, privatev1.SubnetsUpdateRequest_builder{Object: current.GetObject(), UpdateMask: catalogItemUpdateMask("status.state")}.Build())
	Expect(err).NotTo(HaveOccurred())
}

// createCatalogItemMemberFixture authenticates an ordinary member of the item's tenant.
func createCatalogItemMemberFixture(ctx context.Context, tenant string) *grpc.ClientConn {
	return createCatalogItemMemberIdentityFixture(ctx, tenant).Conn
}

func createCatalogItemMemberIdentityFixture(ctx context.Context, tenant string) metadataTestIdentity {
	GinkgoHelper()
	name := resourceFixtureName()
	code, _, err := tool.KeycloakAdminRequest(ctx, http.MethodPost, "/users", map[string]any{"username": name, "enabled": true, "firstName": name, "lastName": "Test"})
	Expect(err).NotTo(HaveOccurred())
	Expect(code).To(Equal(http.StatusCreated))
	_, err = tool.keycloakEnsureUserReady(ctx, name)
	Expect(err).NotTo(HaveOccurred())
	// The tenant fixture deletes fulfillment users and their IDP accounts together.

	Expect(tool.ensureUserInOrg(ctx, name, tenant)).To(Succeed())
	token, err := tool.makeKeycloakTokenSource(ctx, name, usersPassword)
	Expect(err).NotTo(HaveOccurred())
	conn, err := tool.makeGrpcConn(externalServiceAddr, token)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(conn.Close)
	httpClient := tool.makeHttpClient(externalServiceAddr, token)
	DeferCleanup(func() { httpClient.CloseIdleConnections() })
	return metadataTestIdentity{
		Conn:       conn,
		HTTPClient: httpClient,
		TenantID:   tenant,
		Username:   name,
		Password:   usersPassword,
	}
}

const tenantDefaultNetworkingLabel = "osac.openshift.io/default"

// ensureTenantDefaultNetworkingFixture seeds READY tenant default networking and its
// DefaultNetworkingReady condition for tenant/project when a workload omits its attachment.
// Shared catalog items cannot carry tenant-local network defaults, so those Creates rely on
// this tenant-default path. Idempotent: reuses the newest READY default subnet
// only when its virtual network has a matching READY default security group.
func ensureTenantDefaultNetworkingFixture(ctx context.Context, tenant, project string) resourceNetworkFixture {
	GinkgoHelper()
	classID, _ := getOrCreateTenantDefaultNetworkClassFixture(ctx)

	subnets := privatev1.NewSubnetsClient(tool.InternalView().AdminConn())
	groups := privatev1.NewSecurityGroupsClient(tool.InternalView().AdminConn())
	networks := privatev1.NewVirtualNetworksClient(tool.InternalView().AdminConn())
	controllerConn := tool.InternalView().ControllerConn()
	controllerSubnets := privatev1.NewSubnetsClient(controllerConn)
	controllerGroups := privatev1.NewSecurityGroupsClient(controllerConn)
	controllerNetworks := privatev1.NewVirtualNetworksClient(controllerConn)
	classes := privatev1.NewNetworkClassesClient(tool.InternalView().AdminConn())
	filter := fmt.Sprintf(
		"this.metadata.labels[%q] == 'true' && this.metadata.tenant == %q && this.metadata.project == %q && has(this.spec.ipv4_cidr)",
		tenantDefaultNetworkingLabel, tenant, project,
	)
	listed, err := subnets.List(ctx, privatev1.SubnetsListRequest_builder{Filter: &filter}.Build())
	Expect(err).NotTo(HaveOccurred())
	readySubnets := make([]*privatev1.Subnet, 0, len(listed.GetItems()))
	for _, subnet := range listed.GetItems() {
		if subnet.GetMetadata().HasDeletionTimestamp() {
			continue
		}
		if subnet.GetStatus().GetState() != privatev1.SubnetState_SUBNET_STATE_READY {
			continue
		}
		readySubnets = append(readySubnets, subnet)
	}
	sort.Slice(readySubnets, func(i, j int) bool {
		return readySubnets[i].GetMetadata().GetCreationTimestamp().AsTime().After(
			readySubnets[j].GetMetadata().GetCreationTimestamp().AsTime())
	})
	if len(readySubnets) > 0 {
		subnet := readySubnets[0]
		vnID := ""
		if ref := subnet.GetSpec().GetVirtualNetwork(); ref != nil {
			vnID = ref.GetId()
		}
		if vnID != "" {
			vnResponse, vnErr := networks.Get(ctx, privatev1.VirtualNetworksGetRequest_builder{Id: vnID}.Build())
			if vnErr != nil || vnResponse.GetObject().GetMetadata().HasDeletionTimestamp() ||
				vnResponse.GetObject().GetStatus().GetState() != privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY {
				vnID = ""
			}
			if vnID != "" {
				classResponse, classErr := classes.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: classID}.Build())
				if classErr != nil || classResponse.GetObject().GetMetadata().HasDeletionTimestamp() ||
					classResponse.GetObject().GetFabricManager() == "" {
					vnID = ""
				}
			}
		}
		if vnID != "" {
			sgFilter := fmt.Sprintf(
				"this.metadata.labels[%q] == 'true' && this.metadata.tenant == %q && this.metadata.project == %q",
				tenantDefaultNetworkingLabel, tenant, project,
			)
			sgListed, sgErr := groups.List(ctx, privatev1.SecurityGroupsListRequest_builder{Filter: &sgFilter}.Build())
			Expect(sgErr).NotTo(HaveOccurred())
			for _, sg := range sgListed.GetItems() {
				if sg.GetMetadata().HasDeletionTimestamp() {
					continue
				}
				if sg.GetStatus().GetState() != privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY {
					continue
				}
				if sg.GetSpec().GetVirtualNetwork().GetId() == vnID {
					scheduleTenantDefaultNetworkingFixtureCleanup(ctx, tenant)
					Expect(setTenantDefaultNetworkingCondition(ctx, tenant, true)).To(Succeed())
					return resourceNetworkFixture{
						subnetID: subnet.GetId(), securityGroupID: sg.GetId(),
						virtualNetworkID: vnID, networkClassID: classID,
					}
				}
			}
		}
	}

	cleanupIncompleteTenantDefaultNetworkingFixture(ctx, tenant, project, networks)
	scheduleTenantDefaultNetworkingFixtureCleanup(ctx, tenant)

	// The operator is off in service-only tests, so the fixture reports READY.
	// Check the Hub and its Kubernetes objects before clearing stale failures.
	expectNetworkClassStatus(ctx, classes, classID,
		privatev1.NetworkClassState_NETWORK_CLASS_STATE_READY, hubId, "")

	defaultLabels := map[string]string{tenantDefaultNetworkingLabel: "true"}
	meta := privatev1.Metadata_builder{
		Name:    "default",
		Tenant:  tenant,
		Project: project,
		Creator: "system",
		Labels:  defaultLabels,
	}.Build()

	network, err := controllerNetworks.Create(ctx, privatev1.VirtualNetworksCreateRequest_builder{
		Object: privatev1.VirtualNetwork_builder{
			Metadata: meta,
			Spec: privatev1.VirtualNetworkSpec_builder{
				Ipv4Cidr: new("10.201.0.0/16"),
			}.Build(),
		}.Build(),
	}.Build())
	var networkID string
	if status.Code(err) == codes.AlreadyExists {
		existing, listErr := controllerNetworks.List(ctx, privatev1.VirtualNetworksListRequest_builder{
			Filter: new(fmt.Sprintf(
				"this.metadata.name == %q && this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.labels[%q] == 'true'",
				"default", tenant, project, tenantDefaultNetworkingLabel,
			)),
		}.Build())
		Expect(listErr).NotTo(HaveOccurred())
		Expect(existing.GetItems()).To(HaveLen(1), "the existing default VirtualNetwork must match its tenant and project")
		networkID = existing.GetItems()[0].GetId()
	} else {
		Expect(err).NotTo(HaveOccurred())
		networkID = network.GetObject().GetId()
	}

	Eventually(func() privatev1.VirtualNetworkState {
		r, e := networks.Get(ctx, privatev1.VirtualNetworksGetRequest_builder{Id: networkID}.Build())
		Expect(e).NotTo(HaveOccurred())
		return r.GetObject().GetStatus().GetState()
	}, time.Minute, time.Second).Should(BeElementOf(
		privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_PENDING,
		privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
		privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_FAILED,
	))
	waitForNetworkingCR(ctx, listNetworkingCR(
		tool.KubeClient(),
		labels.VirtualNetworkUuid,
		networkID,
		&osacv1alpha1.VirtualNetworkList{},
		func(objects *osacv1alpha1.VirtualNetworkList) int { return len(objects.Items) },
	))
	expectNetworkingResourceHub(ctx, hubId, func(getCtx context.Context) (string, error) {
		response, getErr := networks.Get(getCtx, privatev1.VirtualNetworksGetRequest_builder{Id: networkID}.Build())
		if getErr != nil {
			return "", getErr
		}
		return response.GetObject().GetStatus().GetHub(), nil
	})
	currentVN, err := networks.Get(ctx, privatev1.VirtualNetworksGetRequest_builder{Id: networkID}.Build())
	Expect(err).NotTo(HaveOccurred())
	if currentVN.GetObject().GetStatus().GetState() != privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY {
		currentVN.GetObject().GetStatus().SetState(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY)
		currentVN.GetObject().GetStatus().ClearMessage()
		_, err = networks.Update(ctx, privatev1.VirtualNetworksUpdateRequest_builder{
			Object:     currentVN.GetObject(),
			UpdateMask: catalogItemUpdateMask("status.state", "status.message"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
	}
	Eventually(func(g Gomega) {
		current, getErr := networks.Get(ctx, privatev1.VirtualNetworksGetRequest_builder{Id: networkID}.Build())
		g.Expect(getErr).NotTo(HaveOccurred())
		g.Expect(current.GetObject().GetStatus().GetState()).To(Equal(privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY))
	}, time.Minute, time.Second).Should(Succeed())

	subnetCIDR := defaultSubnetCIDRWithin(currentVN.GetObject().GetSpec().GetIpv4Cidr())
	subnetMeta := privatev1.Metadata_builder{
		Name:    "default-ipv4",
		Tenant:  tenant,
		Project: project,
		Creator: "system",
		Labels:  defaultLabels,
		Annotations: map[string]string{
			"osac.openshift.io/owner-reference": networkID,
		},
	}.Build()
	subnet, err := controllerSubnets.Create(ctx, privatev1.SubnetsCreateRequest_builder{
		Object: privatev1.Subnet_builder{
			Metadata: subnetMeta,
			Spec: privatev1.SubnetSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: networkID}.Build(),
				Ipv4Cidr:       new(subnetCIDR),
			}.Build(),
		}.Build(),
	}.Build())
	var subnetID string
	if status.Code(err) == codes.AlreadyExists {
		existing, listErr := controllerSubnets.List(ctx, privatev1.SubnetsListRequest_builder{
			Filter: new(fmt.Sprintf(
				"this.metadata.name == %q && this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.labels[%q] == 'true' && this.spec.virtual_network.id == %q",
				"default-ipv4", tenant, project, tenantDefaultNetworkingLabel, networkID,
			)),
		}.Build())
		Expect(listErr).NotTo(HaveOccurred())
		Expect(existing.GetItems()).To(HaveLen(1), "the existing default Subnet must belong to its default VirtualNetwork")
		subnetID = existing.GetItems()[0].GetId()
	} else {
		Expect(err).NotTo(HaveOccurred())
		subnetID = subnet.GetObject().GetId()
	}

	Eventually(func() privatev1.SubnetState {
		r, e := subnets.Get(ctx, privatev1.SubnetsGetRequest_builder{Id: subnetID}.Build())
		Expect(e).NotTo(HaveOccurred())
		return r.GetObject().GetStatus().GetState()
	}, time.Minute, time.Second).Should(BeElementOf(
		privatev1.SubnetState_SUBNET_STATE_PENDING,
		privatev1.SubnetState_SUBNET_STATE_READY,
		privatev1.SubnetState_SUBNET_STATE_FAILED,
	))
	waitForNetworkingCR(ctx, listNetworkingCR(
		tool.KubeClient(),
		labels.SubnetUuid,
		subnetID,
		&osacv1alpha1.SubnetList{},
		func(objects *osacv1alpha1.SubnetList) int { return len(objects.Items) },
	))
	expectNetworkingResourceHub(ctx, hubId, func(getCtx context.Context) (string, error) {
		response, getErr := subnets.Get(getCtx, privatev1.SubnetsGetRequest_builder{Id: subnetID}.Build())
		if getErr != nil {
			return "", getErr
		}
		return response.GetObject().GetStatus().GetHub(), nil
	})
	currentSubnet, err := subnets.Get(ctx, privatev1.SubnetsGetRequest_builder{Id: subnetID}.Build())
	Expect(err).NotTo(HaveOccurred())
	if currentSubnet.GetObject().GetStatus().GetState() != privatev1.SubnetState_SUBNET_STATE_READY {
		currentSubnet.GetObject().GetStatus().SetState(privatev1.SubnetState_SUBNET_STATE_READY)
		currentSubnet.GetObject().GetStatus().ClearMessage()
		_, err = subnets.Update(ctx, privatev1.SubnetsUpdateRequest_builder{
			Object:     currentSubnet.GetObject(),
			UpdateMask: catalogItemUpdateMask("status.state", "status.message"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
	}
	Eventually(func(g Gomega) {
		current, getErr := subnets.Get(ctx, privatev1.SubnetsGetRequest_builder{Id: subnetID}.Build())
		g.Expect(getErr).NotTo(HaveOccurred())
		g.Expect(current.GetObject().GetStatus().GetState()).To(Equal(privatev1.SubnetState_SUBNET_STATE_READY))
	}, time.Minute, time.Second).Should(Succeed())

	sgMeta := privatev1.Metadata_builder{
		Name:    "default",
		Tenant:  tenant,
		Project: project,
		Creator: "system",
		Labels:  defaultLabels,
		Annotations: map[string]string{
			"osac.openshift.io/owner-reference": networkID,
		},
	}.Build()
	group, err := controllerGroups.Create(ctx, privatev1.SecurityGroupsCreateRequest_builder{
		Object: privatev1.SecurityGroup_builder{
			Metadata: sgMeta,
			Spec: privatev1.SecurityGroupSpec_builder{
				VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: networkID}.Build(),
			}.Build(),
		}.Build(),
	}.Build())
	var groupID string
	if status.Code(err) == codes.AlreadyExists {
		existing, listErr := controllerGroups.List(ctx, privatev1.SecurityGroupsListRequest_builder{
			Filter: new(fmt.Sprintf(
				"this.metadata.name == %q && this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.labels[%q] == 'true' && this.spec.virtual_network.id == %q",
				"default", tenant, project, tenantDefaultNetworkingLabel, networkID,
			)),
		}.Build())
		Expect(listErr).NotTo(HaveOccurred())
		Expect(existing.GetItems()).To(HaveLen(1), "the existing default SecurityGroup must belong to its default VirtualNetwork")
		groupID = existing.GetItems()[0].GetId()
	} else {
		Expect(err).NotTo(HaveOccurred())
		groupID = group.GetObject().GetId()
	}

	Eventually(func() privatev1.SecurityGroupState {
		r, e := groups.Get(ctx, privatev1.SecurityGroupsGetRequest_builder{Id: groupID}.Build())
		Expect(e).NotTo(HaveOccurred())
		return r.GetObject().GetStatus().GetState()
	}, time.Minute, time.Second).Should(BeElementOf(
		privatev1.SecurityGroupState_SECURITY_GROUP_STATE_PENDING,
		privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
		privatev1.SecurityGroupState_SECURITY_GROUP_STATE_FAILED,
	))
	waitForNetworkingCR(ctx, listNetworkingCR(
		tool.KubeClient(),
		labels.SecurityGroupUuid,
		groupID,
		&osacv1alpha1.SecurityGroupList{},
		func(objects *osacv1alpha1.SecurityGroupList) int { return len(objects.Items) },
	))
	expectNetworkingResourceHub(ctx, hubId, func(getCtx context.Context) (string, error) {
		response, getErr := groups.Get(getCtx, privatev1.SecurityGroupsGetRequest_builder{Id: groupID}.Build())
		if getErr != nil {
			return "", getErr
		}
		return response.GetObject().GetStatus().GetHub(), nil
	})
	currentSG, err := groups.Get(ctx, privatev1.SecurityGroupsGetRequest_builder{Id: groupID}.Build())
	Expect(err).NotTo(HaveOccurred())
	if currentSG.GetObject().GetStatus().GetState() != privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY {
		currentSG.GetObject().GetStatus().SetState(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY)
		currentSG.GetObject().GetStatus().ClearMessage()
		_, err = groups.Update(ctx, privatev1.SecurityGroupsUpdateRequest_builder{
			Object:     currentSG.GetObject(),
			UpdateMask: catalogItemUpdateMask("status.state", "status.message"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
	}
	Eventually(func(g Gomega) {
		current, getErr := groups.Get(ctx, privatev1.SecurityGroupsGetRequest_builder{Id: groupID}.Build())
		g.Expect(getErr).NotTo(HaveOccurred())
		g.Expect(current.GetObject().GetStatus().GetState()).To(Equal(privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY))
		g.Expect(current.GetObject().GetSpec().GetVirtualNetwork().GetId()).To(Equal(networkID))
	}, time.Minute, time.Second).Should(Succeed())
	Expect(setTenantDefaultNetworkingCondition(ctx, tenant, true)).To(Succeed())
	return resourceNetworkFixture{
		subnetID: subnetID, securityGroupID: groupID,
		virtualNetworkID: networkID, networkClassID: classID,
	}
}

// defaultSubnetCIDRWithin returns the fixture Subnet CIDR inside an IPv4 /16 VirtualNetwork CIDR.
// The tenant reconciler can create the default VirtualNetwork first, with the NetworkClass CIDR.
func defaultSubnetCIDRWithin(vnCIDR string) string {
	GinkgoHelper()
	prefix, err := netip.ParsePrefix(vnCIDR)
	Expect(err).NotTo(HaveOccurred(), "parse the default VirtualNetwork CIDR %q", vnCIDR)
	octets := prefix.Masked().Addr().As4()
	octets[2] = 1
	return netip.PrefixFrom(netip.AddrFrom4(octets), 24).String()
}

// cleanupIncompleteTenantDefaultNetworkingFixture removes incomplete defaults
// only when no live tenant owns them. The tenant reconciler recreates defaults
// for live tenants, so the fixture must reuse them instead.
func cleanupIncompleteTenantDefaultNetworkingFixture(
	ctx context.Context,
	tenant, project string,
	networks privatev1.VirtualNetworksClient,
) {
	GinkgoHelper()
	networkFilter := fmt.Sprintf(
		"this.metadata.name == %q && this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.labels[%q] == 'true'",
		"default", tenant, project, tenantDefaultNetworkingLabel,
	)
	networkResponse, err := networks.List(ctx, privatev1.VirtualNetworksListRequest_builder{Filter: &networkFilter}.Build())
	Expect(err).NotTo(HaveOccurred())
	if len(networkResponse.GetItems()) == 0 {
		return
	}
	live, err := tenantIsLive(ctx, tenant)
	Expect(err).NotTo(HaveOccurred())
	if live {
		return
	}
	manager, managerErr := newTestDefaultNetworkingManager()
	Expect(managerErr).NotTo(HaveOccurred())
	Expect(deleteTenantDefaultNetworkingFixture(ctx, manager, tenant)).To(Succeed())
}

func scheduleTenantDefaultNetworkingFixtureCleanup(ctx context.Context, tenant string) {
	GinkgoHelper()
	manager, err := newTestDefaultNetworkingManager()
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func(cleanupCtx context.Context) {
		// The tenant reconciler owns the defaults of every live Tenant. Deleting
		// them makes it recreate each child while this cleanup waits for the
		// parent to go, so the wait never ends. This covers the shared users
		// tenant and any other Tenant object; only defaults of a tenant that
		// has no live Tenant are the fixture's to delete.
		live, err := tenantIsLive(cleanupCtx, tenant)
		Expect(err).NotTo(HaveOccurred())
		if live {
			return
		}
		Expect(deleteTenantDefaultNetworkingFixture(cleanupCtx, manager, tenant)).To(Succeed())
	})
}

// tenantIsLive reports whether a Tenant object exists and is not being deleted.
// A deleting Tenant is offboarded by the reconciler, which removes the defaults.
func tenantIsLive(ctx context.Context, tenant string) (bool, error) {
	tenants := privatev1.NewTenantsClient(tool.InternalView().ControllerConn())
	response, err := tenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: tenant}.Build())
	if status.Code(err) == codes.NotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !response.GetObject().GetMetadata().HasDeletionTimestamp(), nil
}

func newTestDefaultNetworkingManager() (defaultnetworking.Manager, error) {
	return defaultnetworking.NewManager().
		SetLogger(slog.Default()).
		SetConnection(tool.InternalView().ControllerConn()).
		Build()
}

func deleteTenantDefaultNetworkingFixture(ctx context.Context, manager defaultnetworking.Manager, tenant string) error {
	deadline := time.NewTimer(5 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var lastErr error
	for {
		err := manager.Delete(ctx, tenant)
		if err == nil {
			return setTenantDefaultNetworkingCondition(ctx, tenant, false)
		}
		if !errors.Is(err, defaultnetworking.ErrResourcesDeleting) && !stillReferencedByActiveResources(err) {
			return err
		}
		lastErr = err
		if err := clearTenantDefaultNetworkingFinalizers(ctx, tenant); err != nil {
			return fmt.Errorf("clear terminating default networking fixture finalizers: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if lastErr != nil {
				return fmt.Errorf("default networking resources for tenant %q remain after delete: %w",
					tenant, lastErr)
			}
			return fmt.Errorf("default networking resources for tenant %q remain after delete", tenant)
		case <-ticker.C:
		}
	}
}

// setTenantDefaultNetworkingCondition mirrors the tenant controller's readiness
// condition for fixtures that set networking resource states directly.
func setTenantDefaultNetworkingCondition(ctx context.Context, tenant string, ready bool) error {
	tenants := privatev1.NewTenantsClient(tool.InternalView().ControllerConn())
	response, err := tenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: tenant}.Build())
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return err
	}
	object := response.GetObject()
	if !object.HasStatus() {
		object.SetStatus(&privatev1.TenantStatus{})
	}
	conditions := object.GetStatus().GetConditions()
	updated := make([]*privatev1.TenantCondition, 0, len(conditions)+1)
	conditionFound := false
	for _, condition := range conditions {
		if condition.GetType() == privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY {
			conditionFound = true
			if ready {
				condition.SetStatus(privatev1.ConditionStatus_CONDITION_STATUS_TRUE)
				updated = append(updated, condition)
			}
			continue
		}
		updated = append(updated, condition)
	}
	if ready && !conditionFound {
		updated = append(updated, privatev1.TenantCondition_builder{
			Type:   privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		}.Build())
	}
	if !ready && !conditionFound {
		return nil
	}
	object.GetStatus().SetConditions(updated)
	_, err = tenants.Update(ctx, privatev1.TenantsUpdateRequest_builder{
		Object:     object,
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.conditions"}},
	}.Build())
	return err
}

func clearTenantDefaultNetworkingFinalizers(ctx context.Context, tenant string) error {
	admin := tool.InternalView().AdminConn()
	filter := fmt.Sprintf("this.metadata.tenant == %q && this.metadata.labels[%q] == 'true'", tenant, tenantDefaultNetworkingLabel)

	groups := privatev1.NewSecurityGroupsClient(admin)
	groupResponse, err := groups.List(ctx, privatev1.SecurityGroupsListRequest_builder{Filter: &filter}.Build())
	if err != nil {
		return err
	}
	// A controller can update status after List and before Update. Let the
	// outer delete loop re-list the latest version and retry finalizer cleanup.
	for _, object := range groupResponse.GetItems() {
		if !object.GetMetadata().HasDeletionTimestamp() || len(object.GetMetadata().GetFinalizers()) == 0 {
			continue
		}
		object.GetMetadata().SetFinalizers(nil)
		if _, err := groups.Update(ctx, privatev1.SecurityGroupsUpdateRequest_builder{
			Object: object, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}}, Lock: true,
		}.Build()); err != nil && status.Code(err) != codes.NotFound && status.Code(err) != codes.Aborted {
			return err
		}
	}

	subnets := privatev1.NewSubnetsClient(admin)
	subnetResponse, err := subnets.List(ctx, privatev1.SubnetsListRequest_builder{Filter: &filter}.Build())
	if err != nil {
		return err
	}
	for _, object := range subnetResponse.GetItems() {
		if !object.GetMetadata().HasDeletionTimestamp() || len(object.GetMetadata().GetFinalizers()) == 0 {
			continue
		}
		object.GetMetadata().SetFinalizers(nil)
		if _, err := subnets.Update(ctx, privatev1.SubnetsUpdateRequest_builder{
			Object: object, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}}, Lock: true,
		}.Build()); err != nil && status.Code(err) != codes.NotFound && status.Code(err) != codes.Aborted {
			return err
		}
	}

	networks := privatev1.NewVirtualNetworksClient(admin)
	networkResponse, err := networks.List(ctx, privatev1.VirtualNetworksListRequest_builder{Filter: &filter}.Build())
	if err != nil {
		return err
	}
	for _, object := range networkResponse.GetItems() {
		if !object.GetMetadata().HasDeletionTimestamp() || len(object.GetMetadata().GetFinalizers()) == 0 {
			continue
		}
		object.GetMetadata().SetFinalizers(nil)
		if _, err := networks.Update(ctx, privatev1.VirtualNetworksUpdateRequest_builder{
			Object: object, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}}, Lock: true,
		}.Build()); err != nil && status.Code(err) != codes.NotFound && status.Code(err) != codes.Aborted {
			return err
		}
	}
	return nil
}

func getTenantDefaultNetworkFixture(ctx context.Context, tenant, project string) resourceNetworkFixture {
	GinkgoHelper()

	subnets := privatev1.NewSubnetsClient(tool.InternalView().AdminConn())
	groups := privatev1.NewSecurityGroupsClient(tool.InternalView().AdminConn())
	networks := privatev1.NewVirtualNetworksClient(tool.InternalView().AdminConn())
	classes := privatev1.NewNetworkClassesClient(tool.InternalView().AdminConn())
	filter := fmt.Sprintf(
		"this.metadata.labels[%q] == 'true' && this.metadata.tenant == %q && this.metadata.project == %q && has(this.spec.ipv4_cidr)",
		tenantDefaultNetworkingLabel, tenant, project,
	)
	listed, err := subnets.List(ctx, privatev1.SubnetsListRequest_builder{Filter: &filter}.Build())
	Expect(err).NotTo(HaveOccurred())
	readySubnets := append([]*privatev1.Subnet(nil), listed.GetItems()...)
	sort.Slice(readySubnets, func(i, j int) bool {
		return readySubnets[i].GetMetadata().GetCreationTimestamp().AsTime().After(
			readySubnets[j].GetMetadata().GetCreationTimestamp().AsTime())
	})

	for _, subnet := range readySubnets {
		if subnet.GetMetadata().HasDeletionTimestamp() ||
			subnet.GetStatus().GetState() != privatev1.SubnetState_SUBNET_STATE_READY {
			continue
		}
		vnID := subnet.GetSpec().GetVirtualNetwork().GetId()
		vnResponse, err := networks.Get(ctx, privatev1.VirtualNetworksGetRequest_builder{Id: vnID}.Build())
		if err != nil || vnResponse.GetObject().GetMetadata().HasDeletionTimestamp() ||
			vnResponse.GetObject().GetStatus().GetState() != privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY {
			continue
		}
		classID := singletonNetworkClassID(ctx, classes)
		classResponse, err := classes.Get(ctx, privatev1.NetworkClassesGetRequest_builder{Id: classID}.Build())
		if err != nil || classResponse.GetObject().GetMetadata().HasDeletionTimestamp() ||
			classResponse.GetObject().GetFabricManager() == "" {
			continue
		}
		sgFilter := fmt.Sprintf(
			"this.metadata.labels[%q] == 'true' && this.metadata.tenant == %q && this.metadata.project == %q",
			tenantDefaultNetworkingLabel, tenant, project,
		)
		groupsResponse, err := groups.List(ctx, privatev1.SecurityGroupsListRequest_builder{Filter: &sgFilter}.Build())
		Expect(err).NotTo(HaveOccurred())
		for _, group := range groupsResponse.GetItems() {
			if !group.GetMetadata().HasDeletionTimestamp() &&
				group.GetStatus().GetState() == privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY &&
				group.GetSpec().GetVirtualNetwork().GetId() == vnID {
				return resourceNetworkFixture{
					subnetID: subnet.GetId(), securityGroupID: group.GetId(),
					virtualNetworkID: vnID, networkClassID: classID,
				}
			}
		}
	}

	Fail("tenant default networking fixture is missing a READY subnet, virtual network, and security group")
	return resourceNetworkFixture{}
}

func stillReferencedByActiveResources(err error) bool {
	return strings.Contains(err.Error(), "still reference")
}
