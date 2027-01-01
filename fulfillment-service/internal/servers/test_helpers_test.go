/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"k8s.io/client-go/rest"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// unsafeTenantStatus returns a Tenant status that contains every private field that event
// redaction must remove. Tests wrap it in different event envelopes while keeping one fixture.
func unsafeTenantStatus() *privatev1.TenantStatus {
	privateMessage := "private failure detail"
	conditionMessage := "https://backend.example.test/response?token=fixtureUnsafeMessage"
	return privatev1.TenantStatus_builder{
		Onboarded:        true,
		State:            privatev1.TenantState_TENANT_STATE_SYNCED,
		Message:          &privateMessage,
		IdpTenantName:    "idp-tenant",
		BreakGlassUserId: "breakglass-user",
		Conditions: []*privatev1.TenantCondition{
			privatev1.TenantCondition_builder{
				Type:    privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
				Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
				Reason:  new("UnrecognizedReason"),
				Message: &conditionMessage,
			}.Build(),
		},
	}.Build()
}

// commitSuiteTxFixtures commits the suite transaction — including the testTenant row it created — and
// replaces ctx with a transaction-less context that still carries the transaction manager. The suite
// installs a fresh database per spec, so committing cannot leak rows across specs. Catalog inventory
// fills sweep in their own committed transaction, so fixture rows must be committed before a List
// through the cache can see them.
func commitSuiteTxFixtures() {
	if suiteTx != nil {
		ExpectWithOffset(1, suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil
	}
	ctx = database.TxManagerIntoContext(context.Background(), tm)
}

// seedCommittedCatalogFixtures commits the suite transaction and then seeds catalog rows inside an
// independent committed transaction, so the inventory cache's sweep transaction — which never borrows
// the suite transaction — can see them.
func seedCommittedCatalogFixtures(seed func(context.Context)) {
	commitSuiteTxFixtures()
	_, err := database.WithNewTx(ctx, func(txCtx context.Context) (struct{}, error) {
		seed(txCtx)
		return struct{}{}, nil
	})
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
}

func newVariant(title string, content string) *privatev1.DocumentVariant {
	return privatev1.DocumentVariant_builder{
		Title:   title,
		Content: []byte(content),
	}.Build()
}

var documentLanguageTags = []string{
	"en", "es", "fr", "de", "it", "pt", "ru", "ja",
	"ko", "zh", "ar", "hi", "nl", "sv", "pl", "tr",
	"vi", "th", "id", "cs", "el", "he", "hu", "ro",
	"fi", "da", "no", "uk", "bg", "sk", "sl", "lt",
}

func newDocumentVariants(
	tags []string,
	title string,
	content string,
) map[string]*privatev1.DocumentVariant {
	variants := make(map[string]*privatev1.DocumentVariant, len(tags))
	for _, tag := range tags {
		variants[tag] = newVariant(title, content)
	}
	return variants
}

// newExactAggregateVariants returns the fallback and 16 variants that exactly reach the
// 1,048,576-byte aggregate content limit shared by validation and server tests.
func newExactAggregateVariants() (map[string]*privatev1.DocumentVariant, string) {
	fallback := "en"
	keys := documentLanguageTags[:16]
	keyBytes := len(strings.Join(keys, ""))
	variants := make(map[string]*privatev1.DocumentVariant, len(keys))
	for index, key := range keys {
		contentSize := maxDocumentVariantBytes
		if index == len(keys)-1 {
			contentSize = maxDocumentAggregateBytes -
				maxDocumentVariantBytes*(len(keys)-1) - keyBytes - len(fallback)
		}
		variants[key] = newVariant("", strings.Repeat("a", contentSize))
	}
	return variants, fallback
}

// stubHubClientProvider is a test double for HubClientProvider that returns a fixed client.
type stubHubClientProvider struct {
	client    clnt.Client
	config    *rest.Config
	namespace string
}

func (s *stubHubClientProvider) GetClient(_ context.Context, _ string) (*HubClientInfo, error) {
	return &HubClientInfo{
		Client:    s.client,
		Config:    s.config,
		Namespace: s.namespace,
	}, nil
}

func (s *stubHubClientProvider) EvictClient(_ string) {
	// No-op for stub
}

// hubClientProviderWithEvictionTracking is a test double for HubClientProvider that tracks EvictClient calls.
type hubClientProviderWithEvictionTracking struct {
	client        clnt.Client
	config        *rest.Config
	namespace     string
	evictedHubIDs []string
}

func (h *hubClientProviderWithEvictionTracking) GetClient(_ context.Context, _ string) (*HubClientInfo, error) {
	return &HubClientInfo{
		Client:    h.client,
		Config:    h.config,
		Namespace: h.namespace,
	}, nil
}

func (h *hubClientProviderWithEvictionTracking) EvictClient(hubID string) {
	h.evictedHubIDs = append(h.evictedHubIDs, hubID)
}

func createComputeInstanceInState(
	ctx context.Context,
	computeInstanceDao *dao.GenericDAO[*privatev1.ComputeInstance],
	state privatev1.ComputeInstanceState,
	hubIDs ...string,
) *privatev1.ComputeInstance {
	hubID := "network-hub-a"
	if len(hubIDs) > 0 {
		hubID = hubIDs[0]
	}
	status := privatev1.ComputeInstanceStatus_builder{State: state, Hub: hubID}
	if state == privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING {
		status.Interfaces = []*privatev1.ComputeInstanceInterfaceStatus{
			privatev1.ComputeInstanceInterfaceStatus_builder{Name: "primary", IpAddress: "10.0.0.10"}.Build(),
		}
		status.ComputeNetworkAttachmentStatuses = []*privatev1.ComputeNetworkAttachmentStatus{
			privatev1.ComputeNetworkAttachmentStatus_builder{IpAddress: "10.0.0.10"}.Build(),
		}
		status.Conditions = []*privatev1.ComputeInstanceCondition{privatev1.ComputeInstanceCondition_builder{
			Type:   privatev1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_READY,
			Status: privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		}.Build()}
	}
	resp, err := computeInstanceDao.Create().SetObject(
		privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{
				Tenant: "shared",
				Name:   fmt.Sprintf("test-%s", uuid.NewString()[:8]),
			}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "general.small"}.Build(),
			}.Build(),
			Status: status.Build(),
		}.Build(),
	).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	return resp.GetObject()
}

// createDiskImageWithLifecycle seeds a DiskImage with the given lifecycle directly through
// the DAO as a shared/global image, so a tenancy-filtered DAO resolves it. Id and Name are
// set to the same value so a string default resolves whether treated as an id or a name.
// Note: unit tests call servers directly, so the gRPC reference-validation interceptor is
// not in the chain — existence is exercised by the handler's own lookup.
func createDiskImageWithLifecycle(
	name string,
	lifecycle privatev1.DiskImageLifecycle,
	deprecation *privatev1.DiskImageDeprecation,
) {
	diskImagesDao, err := dao.NewGenericDAO[*privatev1.DiskImage]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())

	_, err = diskImagesDao.Create().SetObject(
		privatev1.DiskImage_builder{
			Id: name,
			Metadata: privatev1.Metadata_builder{
				Name:   name,
				Tenant: auth.SharedTenant,
			}.Build(),
			Spec: privatev1.DiskImageSpec_builder{
				Lifecycle:    lifecycle,
				Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
				Deprecation:  deprecation,
			}.Build(),
		}.Build(),
	).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
}

// seedClusterTenantDefaultNetworking seeds a labeled default VirtualNetwork, Subnet (with IPv4 CIDR,
// READY), and SecurityGroup (READY) for the given tenant/project so Cluster Create can complete
// omitted/partial network_attachment from tenant defaults. Project may be empty.
func seedClusterTenantDefaultNetworking(ctx context.Context, tenant, project string) {
	suffix := tenant
	if project != "" {
		suffix = tenant + "-" + project
	}
	vnID := "tenant-default-vn-" + suffix
	subnetID := "tenant-default-subnet-" + suffix
	sgID := "tenant-default-sg-" + suffix

	vnDao, err := dao.NewGenericDAO[*privatev1.VirtualNetwork]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	_, err = vnDao.Create().SetObject(privatev1.VirtualNetwork_builder{
		Id: vnID,
		Metadata: privatev1.Metadata_builder{
			Name:    vnID,
			Tenant:  tenant,
			Project: project,
			Labels:  map[string]string{defaultLabel: "true"},
		}.Build(),
		Spec: privatev1.VirtualNetworkSpec_builder{Ipv4Cidr: new("10.200.0.0/16")}.Build(),
		Status: privatev1.VirtualNetworkStatus_builder{
			State: privatev1.VirtualNetworkState_VIRTUAL_NETWORK_STATE_READY,
			Hub:   "network-hub-a",
		}.Build(),
	}.Build()).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())

	subnetsDao, err := dao.NewGenericDAO[*privatev1.Subnet]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	_, err = subnetsDao.Create().SetObject(privatev1.Subnet_builder{
		Id: subnetID,
		Metadata: privatev1.Metadata_builder{
			Name:    subnetID,
			Tenant:  tenant,
			Project: project,
			Labels:  map[string]string{defaultLabel: "true"},
		}.Build(),
		Spec: privatev1.SubnetSpec_builder{
			VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
			Ipv4Cidr:       new("10.200.0.0/24"),
		}.Build(),
		Status: privatev1.SubnetStatus_builder{
			State: privatev1.SubnetState_SUBNET_STATE_READY,
			Hub:   "network-hub-a",
			Ipam: privatev1.SubnetIPAM_builder{
				GatewayIpv4:       "10.200.0.1",
				OverlayIpv4Cidrs:  []string{"10.200.0.0/25"},
				PhysicalIpv4Cidrs: []string{"10.200.0.128/26"},
				LbVipIpv4Cidrs:    []string{"10.200.0.192/26"},
			}.Build(),
		}.Build(),
	}.Build()).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())

	sgDao, err := dao.NewGenericDAO[*privatev1.SecurityGroup]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
	_, err = sgDao.Create().SetObject(privatev1.SecurityGroup_builder{
		Id: sgID,
		Metadata: privatev1.Metadata_builder{
			Name:    sgID,
			Tenant:  tenant,
			Project: project,
			Labels:  map[string]string{defaultLabel: "true"},
		}.Build(),
		Spec: privatev1.SecurityGroupSpec_builder{
			VirtualNetwork: privatev1.VirtualNetworkLocalReference_builder{Id: vnID}.Build(),
		}.Build(),
		Status: privatev1.SecurityGroupStatus_builder{
			State: privatev1.SecurityGroupState_SECURITY_GROUP_STATE_READY,
			Hub:   "network-hub-a",
		}.Build(),
	}.Build()).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
}

// createTenant seeds a Tenant row through the universal suite DAO. Non-shared tenants must exist
// before a DiskImage can reference them: the reverse-reference trigger rejects a disk image whose
// tenant is unknown.
func createTenant(id string) {
	tenantsDao, err := dao.NewGenericDAO[*privatev1.Tenant]().
		SetLogger(logger).
		SetTableName("tenants").
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())

	_, err = tenantsDao.Create().SetObject(
		privatev1.Tenant_builder{
			Id: id,
			Metadata: privatev1.Metadata_builder{
				Name:   id,
				Tenant: id,
			}.Build(),
		}.Build(),
	).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
}

// seedTenantDefaultNetworking seeds READY default networking for the tenant (see seedReadyDefaultNetworking) and
// returns the default Subnet, SecurityGroup and VirtualNetwork. Defaults are per tenant; the project and the fabric
// manager are ignored.
func seedTenantDefaultNetworking(tenant, _ string, _ *string) (subnetID, securityGroupID, virtualNetworkID string) {
	fixture := seedReadyDefaultNetworking(tenant, 0)
	return fixture.subnetID, fixture.securityGroupID, fixture.virtualNetworkID
}

// createAvailableDiskImageInTenant seeds an AVAILABLE DiskImage with an explicit id, name, and
// tenant through the universal suite DAO (an unfiltered write). Used by the name-collision
// precedence tests, where a shared image and one or more same-name tenant images must coexist so
// the resolver's own-tenant-then-shared tie-break can be exercised. Unlike
// createDiskImageWithLifecycle (which only seeds shared images with Id == Name), this decouples id
// from name so a by-id lookup can be distinguished from a by-name lookup.
func createAvailableDiskImageInTenant(id, name, tenant string) {
	diskImagesDao, err := dao.NewGenericDAO[*privatev1.DiskImage]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).ToNot(HaveOccurred())

	_, err = diskImagesDao.Create().SetObject(
		privatev1.DiskImage_builder{
			Id: id,
			Metadata: privatev1.Metadata_builder{
				Name:   name,
				Tenant: tenant,
			}.Build(),
			Spec: privatev1.DiskImageSpec_builder{
				Lifecycle:    privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
				Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
			}.Build(),
		}.Build(),
	).Do(ctx)
	ExpectWithOffset(1, err).ToNot(HaveOccurred())
}
