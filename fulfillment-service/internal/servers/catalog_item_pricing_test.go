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
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/billing/pricing"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// catalogPricingResolverSpy records the inputs it resolved. Catalog pricing resolves items in parallel, so the spy
// guards its records with a mutex: resolve appends under the lock and readers take a snapshot with recordedInputs
// instead of touching the shared slice.
type catalogPricingResolverSpy struct {
	mu     sync.Mutex
	inputs []catalogPricingInput
}

func (s *catalogPricingResolverSpy) prepare(context.Context) *catalogPricingTarget {
	return &catalogPricingTarget{}
}

func (s *catalogPricingResolverSpy) resolve(_ context.Context, _ *catalogPricingTarget,
	input catalogPricingInput) *publicv1.CatalogItemPricing {
	s.mu.Lock()
	s.inputs = append(s.inputs, input)
	s.mu.Unlock()
	components := make([]*publicv1.CatalogPriceComponent, 0, len(input.components))
	for _, component := range input.components {
		components = append(components, publicv1.CatalogPriceComponent_builder{
			Id: component.id, Attribute: component.request.Dimension,
			Amount: "0.25", Unit: "second", Description: component.description,
		}.Build())
	}
	currency := "USD"
	return publicv1.CatalogItemPricing_builder{
		Status:       publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT,
		CurrencyCode: &currency, Components: components, PriceMayVary: input.priceMayVary,
		AsOf: timestamppb.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)),
	}.Build()
}

// recordedInputs returns a copy of the inputs recorded so far, in resolution order.
func (s *catalogPricingResolverSpy) recordedInputs() []catalogPricingInput {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]catalogPricingInput(nil), s.inputs...)
}

func catalogPricingCallerContext(tenant string) context.Context {
	return auth.ContextWithSubject(ctx, &auth.Subject{User: "catalog-pricing-test", Tenant: tenant, Tenants: auth.AllTenants})
}

func withCatalogPricingCaller[T any](callerCtx context.Context,
	call func(context.Context) (T, error)) (T, error) {
	if suiteTx != nil {
		commitSuiteTxFixtures()
	}
	requestBaseCtx := database.TxManagerIntoContext(context.Background(), tm)
	return database.WithNewTx(requestBaseCtx, func(txCtx context.Context) (T, error) {
		requestCtx := auth.ContextWithSubject(txCtx, auth.SubjectFromContext(callerCtx))
		return call(requestCtx)
	})
}

func withCatalogPricingRequest[T any](tenant string,
	call func(context.Context) (T, error)) (T, error) {
	callerCtx := auth.ContextWithSubject(context.Background(),
		&auth.Subject{User: "catalog-pricing-test", Tenant: tenant, Tenants: auth.AllTenants})
	return withCatalogPricingCaller(callerCtx, call)
}

type blockingCatalogPricingAdapter struct {
	billing.Adapter
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (a *blockingCatalogPricingAdapter) FindServiceByName(ctx context.Context, name string) (billing.ServiceRef, error) {
	a.once.Do(func() { close(a.started) })
	select {
	case <-a.release:
		return a.Adapter.FindServiceByName(ctx, name)
	case <-ctx.Done():
		return billing.ServiceRef{}, ctx.Err()
	}
}

func seedComputeCatalogPricingItem(callCtx context.Context, name, tenant string, published bool,
	fields *privatev1.ComputeInstanceCatalogItemFields) string {
	item := privatev1.ComputeInstanceCatalogItem_builder{
		Id: uuid.NewString(),
		Metadata: privatev1.Metadata_builder{
			Name: name, Tenant: tenant, Creator: "catalog-pricing-test",
			Annotations: map[string]string{"osac.openshift.io/tenant": tenant},
		}.Build(),
		Title: name, Published: published,
		Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "template-id"}.Build(),
		Fields:   fields,
	}.Build()
	database, err := dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
	Expect(err).ToNot(HaveOccurred())
	_, err = database.Create().SetObject(item).Do(callCtx)
	Expect(err).ToNot(HaveOccurred())
	return item.GetId()
}

func seedClusterCatalogPricingItem(callCtx context.Context, name, tenant string, published bool,
	fields *privatev1.ClusterCatalogItemFields) string {
	item := privatev1.ClusterCatalogItem_builder{
		Id: uuid.NewString(),
		Metadata: privatev1.Metadata_builder{
			Name: name, Tenant: tenant, Creator: "catalog-pricing-test",
			Annotations: map[string]string{"osac.openshift.io/tenant": tenant},
		}.Build(),
		Title: name, Published: published,
		Template: privatev1.ClusterTemplateReference_builder{Id: "cluster-template-id"}.Build(),
		Fields:   fields,
	}.Build()
	database, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().SetLogger(logger).SetTenancyLogic(tenancy).Build()
	Expect(err).ToNot(HaveOccurred())
	_, err = database.Create().SetObject(item).Do(callCtx)
	Expect(err).ToNot(HaveOccurred())
	return item.GetId()
}

func computeCatalogPricingFields() *privatev1.ComputeInstanceCatalogItemFields {
	return privatev1.ComputeInstanceCatalogItemFields_builder{
		InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
			Editable: privatev1.EditableInstanceTypeReferenceField_builder{
				DefaultValue: privatev1.InstanceTypeReference_builder{Id: "type-id", Name: "small"}.Build(),
			}.Build(),
		}.Build(),
		DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
			Editable: privatev1.EditableDiskImageReferenceField_builder{
				DefaultValue: privatev1.DiskImageReference_builder{Id: "image-id", Name: "fedora"}.Build(),
			}.Build(),
		}.Build(),
		BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
			SizeGib: privatev1.Int32FieldPolicy_builder{
				Locked: proto.Int32(40),
			}.Build(),
			StorageTier: privatev1.StorageTierReferenceFieldPolicy_builder{
				Locked: privatev1.StorageTierReference_builder{Id: "tier-id", Name: "fast"}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}

// testCatalogPricing builds the catalog pricing that test servers share. A nil provider or resolver keeps the defaults.
func testCatalogPricing(provider *billing.Provider, resolver catalogPricingResolver) *CatalogPricing {
	catalogPricing, err := NewCatalogPricing().SetLogger(logger).SetProvider(provider).SetResolver(resolver).Build()
	Expect(err).ToNot(HaveOccurred())
	return catalogPricing
}

func catalogPricingServerSpy(resolver *catalogPricingResolverSpy) *ComputeInstanceCatalogItemsServer {
	server, err := NewComputeInstanceCatalogItemsServer().
		SetLogger(logger).
		SetAttributionLogic(attribution).
		SetTenancyLogic(tenancy).
		SetCatalogPricing(testCatalogPricing(nil, resolver)).
		Build()
	Expect(err).ToNot(HaveOccurred())
	return server
}

func findCatalogPricingComponent(input catalogPricingInput, dimension, value string) pricedComponent {
	for _, component := range input.components {
		if component.request.Dimension == dimension && component.request.Values[dimension] == value {
			return component
		}
	}
	Fail("no component for " + dimension + "=" + value)
	return pricedComponent{}
}

var _ = Describe("Public catalog item pricing", func() {
	It("enriches List and Get once per item using locked and default metered values", func() {
		callCtx := catalogPricingCallerContext(testTenant)
		resolver := &catalogPricingResolverSpy{}
		server := catalogPricingServerSpy(resolver)
		id := seedComputeCatalogPricingItem(callCtx, "pricing-vm-"+uuid.NewString(), testTenant, true, computeCatalogPricingFields())
		secondID := seedComputeCatalogPricingItem(callCtx, "pricing-vm-"+uuid.NewString(), testTenant, true, computeCatalogPricingFields())

		listed, err := withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsListResponse, error) {
			return server.List(requestCtx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		var item *publicv1.ComputeInstanceCatalogItem
		var second *publicv1.ComputeInstanceCatalogItem
		for _, candidate := range listed.GetItems() {
			if candidate.GetId() == id {
				item = candidate
			} else if candidate.GetId() == secondID {
				second = candidate
			}
		}
		Expect(item).ToNot(BeNil())
		Expect(second).ToNot(BeNil())
		Expect(item.GetPricing().GetStatus()).To(Equal(
			publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(second.GetPricing()).ToNot(BeNil())
		Expect(item.GetPricing().GetPriceMayVary()).To(BeTrue())
		Expect(item.GetPricing().GetComponents()).To(HaveLen(2))
		recorded := resolver.recordedInputs()
		Expect(recorded).To(HaveLen(2))
		Expect([]string{recorded[0].itemID, recorded[1].itemID}).To(ConsistOf(id, secondID))
		Expect(recorded[0].components).To(HaveLen(2))
		Expect(recorded[0].priceMayVary).To(BeTrue())

		instanceType := findCatalogPricingComponent(recorded[0], "instance_type", "small")
		Expect(instanceType.id).To(Equal("compute_instance.instance_type.small"))
		Expect(instanceType.request.Values).To(HaveKeyWithValue("image", "fedora"))
		Expect(instanceType.request.Values).To(HaveKeyWithValue("boot_disk_storage_tier", "fast"))
		bootDisk := findCatalogPricingComponent(recorded[0], "boot_disk_size_gib", "40")
		Expect(bootDisk.request.Values).To(HaveKeyWithValue("instance_type", "small"))
		Expect(bootDisk.request.Values).To(HaveKeyWithValue("image", "fedora"))

		got, err := withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: id}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetPricing()).ToNot(BeNil())
		recorded = resolver.recordedInputs()
		Expect(recorded).To(HaveLen(3))
		Expect(recorded[2].itemID).To(Equal(id))
	})

	It("omits pricing for items without metered default values", func() {
		callCtx := catalogPricingCallerContext(testTenant)
		resolver := &catalogPricingResolverSpy{}
		server := catalogPricingServerSpy(resolver)
		fields := privatev1.ComputeInstanceCatalogItemFields_builder{
			DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
				Locked: privatev1.DiskImageReference_builder{Id: "image-id", Name: "fedora"}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				StorageTier: privatev1.StorageTierReferenceFieldPolicy_builder{
					Locked: privatev1.StorageTierReference_builder{Id: "tier-id", Name: "fast"}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		id := seedComputeCatalogPricingItem(callCtx, "condition-only-vm-"+uuid.NewString(), testTenant, true, fields)
		got, err := withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: id}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetPricing()).To(BeNil())
		Expect(resolver.recordedInputs()).To(BeEmpty())
	})

	It("keeps each cluster node set's values together in one resolution", func() {
		callCtx := catalogPricingCallerContext(testTenant)
		resolver := &catalogPricingResolverSpy{}
		server, err := NewClusterCatalogItemsServer().
			SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenancy).
			SetCatalogPricing(testCatalogPricing(nil, resolver)).Build()
		Expect(err).ToNot(HaveOccurred())
		fields := privatev1.ClusterCatalogItemFields_builder{
			NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
				Locked: privatev1.ClusterNodeSetMap_builder{Items: map[string]*privatev1.ClusterCatalogNodeSet{
					"workers-small": privatev1.ClusterCatalogNodeSet_builder{
						Size: 3, BareMetal: privatev1.ClusterBareMetalWorkers_builder{
							InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "b1", Name: "small"}.Build(),
						}.Build(),
					}.Build(),
					"workers-large": privatev1.ClusterCatalogNodeSet_builder{
						Size: 5, BareMetal: privatev1.ClusterBareMetalWorkers_builder{
							InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "b2", Name: "large"}.Build(),
						}.Build(),
					}.Build(),
				}}.Build(),
			}.Build(),
		}.Build()
		id := seedClusterCatalogPricingItem(callCtx, "multi-node-cluster-"+uuid.NewString(), testTenant, true, fields)

		got, err := withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
			*publicv1.ClusterCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: id}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetPricing()).ToNot(BeNil())
		recorded := resolver.recordedInputs()
		Expect(recorded).To(HaveLen(1))
		Expect(recorded[0].components).To(HaveLen(4))
		Expect(recorded[0].priceMayVary).To(BeFalse())
		for _, component := range recorded[0].components {
			if component.request.Dimension == "node_count" && component.request.Values["node_count"] == "3" {
				Expect(component.request.Values).To(HaveKeyWithValue("baremetal_instance_type", "small"))
			}
			if component.request.Dimension == "node_count" && component.request.Values["node_count"] == "5" {
				Expect(component.request.Values).To(HaveKeyWithValue("baremetal_instance_type", "large"))
			}
		}
	})

	It("releases the database connection before provider pricing on all public catalog reads", func() {
		computeFields := privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Locked: privatev1.InstanceTypeReference_builder{Id: "type-id", Name: "small"}.Build(),
			}.Build(),
		}.Build()
		computeID := seedComputeCatalogPricingItem(ctx, "post-commit-compute-"+uuid.NewString(), testTenant, true,
			computeFields)
		clusterFields := privatev1.ClusterCatalogItemFields_builder{
			NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
				Locked: privatev1.ClusterNodeSetMap_builder{Items: map[string]*privatev1.ClusterCatalogNodeSet{
					"workers-small": privatev1.ClusterCatalogNodeSet_builder{
						Size: 3, BareMetal: privatev1.ClusterBareMetalWorkers_builder{
							InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: "b1", Name: "small"}.Build(),
						}.Build(),
					}.Build(),
				}}.Build(),
			}.Build(),
		}.Build()
		clusterID := seedClusterCatalogPricingItem(ctx, "post-commit-cluster-"+uuid.NewString(), testTenant, true,
			clusterFields)
		accountID := seedCatalogPricingAccount(ctx, "provider-acct-post-commit", "USD",
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		seedCatalogPricingAssignmentWithState(ctx, testTenant, accountID,
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED)
		commitSuiteTxFixtures()

		scenario := billingfake.Scenario{Services: []billingfake.ServiceSpec{
			{
				ID: "compute-service", Name: serviceComputeInstance,
				Attributes: []billing.PriceableAttribute{{ID: "instance-type-id", Name: dimensionInstanceType}},
				Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{{
					DimensionID: "instance-type-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
					AttributeValues: []billing.AttributeValue{{Name: dimensionInstanceType, Value: "small"}},
				}}}},
			},
			{
				ID: "cluster-service", Name: serviceCluster,
				Attributes: []billing.PriceableAttribute{
					{ID: "node-count-id", Name: dimensionNodeCount},
					{ID: "node-type-id", Name: dimensionBaremetalInstanceType},
				},
				Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
					{DimensionID: "node-count-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
						AttributeValues: []billing.AttributeValue{
							{Name: dimensionNodeCount, Value: "3"},
							{Name: dimensionBaremetalInstanceType, Value: "small"},
						}},
					{DimensionID: "node-type-id", PriceMethod: "QUANTITY", UnitRate: "0.50",
						AttributeValues: []billing.AttributeValue{
							{Name: dimensionNodeCount, Value: "3"},
							{Name: dimensionBaremetalInstanceType, Value: "small"},
						}},
				}}},
			},
		}}
		type catalogRead func(context.Context, *ComputeInstanceCatalogItemsServer,
			*ClusterCatalogItemsServer) (func() *publicv1.CatalogItemPricing, error)
		reads := []struct {
			name string
			call catalogRead
		}{
			{name: "compute List", call: func(requestCtx context.Context, compute *ComputeInstanceCatalogItemsServer,
				_ *ClusterCatalogItemsServer) (func() *publicv1.CatalogItemPricing, error) {
				response, err := compute.List(requestCtx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{}.Build())
				if err != nil {
					return nil, err
				}
				for _, item := range response.GetItems() {
					if item.GetId() == computeID {
						return item.GetPricing, nil
					}
				}
				return nil, fmt.Errorf("compute catalog item %s missing from List", computeID)
			}},
			{name: "compute Get", call: func(requestCtx context.Context, compute *ComputeInstanceCatalogItemsServer,
				_ *ClusterCatalogItemsServer) (func() *publicv1.CatalogItemPricing, error) {
				response, err := compute.Get(requestCtx,
					publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: computeID}.Build())
				if err != nil {
					return nil, err
				}
				return response.GetObject().GetPricing, nil
			}},
			{name: "cluster List", call: func(requestCtx context.Context, _ *ComputeInstanceCatalogItemsServer,
				cluster *ClusterCatalogItemsServer) (func() *publicv1.CatalogItemPricing, error) {
				response, err := cluster.List(requestCtx, publicv1.ClusterCatalogItemsListRequest_builder{}.Build())
				if err != nil {
					return nil, err
				}
				for _, item := range response.GetItems() {
					if item.GetId() == clusterID {
						return item.GetPricing, nil
					}
				}
				return nil, fmt.Errorf("cluster catalog item %s missing from List", clusterID)
			}},
			{name: "cluster Get", call: func(requestCtx context.Context, _ *ComputeInstanceCatalogItemsServer,
				cluster *ClusterCatalogItemsServer) (func() *publicv1.CatalogItemPricing, error) {
				response, err := cluster.Get(requestCtx,
					publicv1.ClusterCatalogItemsGetRequest_builder{Id: clusterID}.Build())
				if err != nil {
					return nil, err
				}
				return response.GetObject().GetPricing, nil
			}},
		}

		for _, read := range reads {
			By(read.name)
			fake := billingfake.New(scenario)
			adapter := &blockingCatalogPricingAdapter{
				Adapter: fake, started: make(chan struct{}), release: make(chan struct{}),
			}
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(adapter.release) }) }
			DeferCleanup(unblock)
			provider := billing.NewProvider(billingfake.Key, adapter, nil)
			catalogPricing := testCatalogPricing(provider, nil)
			compute, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).
				SetAttributionLogic(attribution).SetTenancyLogic(tenancy).
				SetCatalogPricing(catalogPricing).Build()
			Expect(err).ToNot(HaveOccurred())
			cluster, err := NewClusterCatalogItemsServer().SetLogger(logger).
				SetAttributionLogic(attribution).SetTenancyLogic(tenancy).
				SetCatalogPricing(catalogPricing).Build()
			Expect(err).ToNot(HaveOccurred())

			type result struct {
				pricing *publicv1.CatalogItemPricing
				err     error
			}
			completed := make(chan result, 1)
			go func() {
				getPricing, err := withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
					func() *publicv1.CatalogItemPricing, error) {
					return read.call(requestCtx, compute, cluster)
				})
				var priced *publicv1.CatalogItemPricing
				if getPricing != nil {
					priced = getPricing()
				}
				completed <- result{pricing: priced, err: err}
			}()

			Eventually(adapter.started).Should(BeClosed())
			Expect(testPool.Stat().AcquiredConns()).To(BeZero())
			unblock()
			var got result
			Eventually(completed).Should(Receive(&got))
			Expect(got.err).ToNot(HaveOccurred())
			Expect(got.pricing).ToNot(BeNil())
			Expect(got.pricing.GetStatus()).To(Equal(
				publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		}
	})

	It("prices identical default disks and node sets as distinct components", func() {
		diskRate := billingfake.RateCardSpec{Rows: []billing.RateRow{{
			DimensionID: "disk-size-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
			AttributeValues: []billing.AttributeValue{
				{Name: dimensionAdditionalDiskSize, Value: "100"},
				{Name: dimensionAdditionalStorageTier, Value: "fast"},
			},
		}}}
		nodeRates := billingfake.RateCardSpec{Rows: []billing.RateRow{
			{DimensionID: "node-count-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
				AttributeValues: []billing.AttributeValue{
					{Name: dimensionNodeCount, Value: "3"},
					{Name: dimensionBaremetalInstanceType, Value: "small"},
				}},
			{DimensionID: "node-type-id", PriceMethod: "QUANTITY", UnitRate: "0.50",
				AttributeValues: []billing.AttributeValue{
					{Name: dimensionNodeCount, Value: "3"},
					{Name: dimensionBaremetalInstanceType, Value: "small"},
				}},
		}}
		fake := billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{
			{ID: "compute-service", Name: serviceComputeInstance,
				Attributes: []billing.PriceableAttribute{
					{ID: "disk-size-id", Name: dimensionAdditionalDiskSize},
					{ID: "disk-tier-id", Name: dimensionAdditionalStorageTier},
				}, Rates: map[string]billingfake.RateCardSpec{"USD": diskRate}},
			{ID: "cluster-service", Name: serviceCluster,
				Attributes: []billing.PriceableAttribute{
					{ID: "node-count-id", Name: dimensionNodeCount},
					{ID: "node-type-id", Name: dimensionBaremetalInstanceType},
				}, Rates: map[string]billingfake.RateCardSpec{"USD": nodeRates}},
		}})
		provider := fake.Provider()
		adapter, err := provider.Adapter()
		Expect(err).ToNot(HaveOccurred())
		pricer, err := pricing.NewCatalogPricer(pricing.CatalogOptions{})
		Expect(err).ToNot(HaveOccurred())
		status := privatev1.BillingAccountStatus_builder{ProviderAccountReference: "provider-account"}.Build()
		status.SetBaseCurrency("USD")
		target := &catalogPricingTarget{
			tenant: "pricing-test", account: privatev1.BillingAccount_builder{Id: "account", Status: status}.Build(),
			adapter: adapter,
		}
		resolver := &tenantCatalogPricingResolver{provider: provider, pricer: pricer}
		pricedIDsAndAmounts := func(result *publicv1.CatalogItemPricing) map[string]string {
			components := make(map[string]string, len(result.GetComponents()))
			for _, component := range result.GetComponents() {
				components[component.GetId()] = component.GetAmount()
			}
			return components
		}

		disk := privatev1.ComputeInstanceDisk_builder{
			SizeGib: proto.Int32(100), StorageTier: privatev1.StorageTierReference_builder{Name: "fast"}.Build(),
		}.Build()
		diskList := privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{disk, disk}}.Build()
		computeItem := privatev1.ComputeInstanceCatalogItem_builder{
			Id: "duplicate-disks",
			Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
				AdditionalDisks: privatev1.ComputeInstanceDiskListFieldPolicy_builder{
					Editable: privatev1.EditableComputeInstanceDiskList_builder{DefaultValue: diskList}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		computeInput := catalogPricingInputFromInventory(aggregateCatalogPricingInventory(
			[]*privatev1.ComputeInstanceCatalogItem{computeItem}, nil), serviceComputeInstance, computeItem.GetId())
		computePrice := resolver.resolve(context.Background(), target, computeInput)
		Expect(computePrice.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(pricedIDsAndAmounts(computePrice)).To(Equal(map[string]string{
			"compute_instance.additional_disk_size_gib.100.additional_storage_tier.fast.position.1": "0.25",
			"compute_instance.additional_disk_size_gib.100.additional_storage_tier.fast.position.2": "0.25",
		}))

		nodeSet := func() *privatev1.ClusterCatalogNodeSet {
			return privatev1.ClusterCatalogNodeSet_builder{
				Size: 3, BareMetal: privatev1.ClusterBareMetalWorkers_builder{
					InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "small"}.Build(),
				}.Build(),
			}.Build()
		}
		nodeSets := privatev1.ClusterNodeSetMap_builder{Items: map[string]*privatev1.ClusterCatalogNodeSet{
			"workers-a": nodeSet(), "workers-b": nodeSet(),
		}}.Build()
		clusterItem := privatev1.ClusterCatalogItem_builder{
			Id: "duplicate-node-sets",
			Fields: privatev1.ClusterCatalogItemFields_builder{
				NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
					Editable: privatev1.EditableClusterNodeSetMap_builder{DefaultValue: nodeSets}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		clusterInput := catalogPricingInputFromInventory(aggregateCatalogPricingInventory(nil,
			[]*privatev1.ClusterCatalogItem{clusterItem}), serviceCluster, clusterItem.GetId())
		clusterPrice := resolver.resolve(context.Background(), target, clusterInput)
		Expect(clusterPrice.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(pricedIDsAndAmounts(clusterPrice)).To(Equal(map[string]string{
			"cluster.baremetal_instance_type.small.node_count.3.node_set.workers-a": "0.5",
			"cluster.baremetal_instance_type.small.node_count.3.node_set.workers-b": "0.5",
			"cluster.node_count.3.baremetal_instance_type.small.node_set.workers-a": "0.25",
			"cluster.node_count.3.baremetal_instance_type.small.node_set.workers-b": "0.25",
		}))
	})

	It("does not call the pricing seam when Get returns no item", func() {
		resolver := &catalogPricingResolverSpy{}
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(nil, resolver)).Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx,
				publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: uuid.NewString()}.Build())
		})
		Expect(err).To(HaveOccurred())
		Expect(resolver.recordedInputs()).To(BeEmpty())
	})

	It("ignores client-supplied output-only pricing on create", func() {
		callCtx := catalogPricingCallerContext(testTenant)
		Expect(seedComputeCatalogItemTemplate(callCtx, testTenant, "", "pricing-template-id")).To(Succeed())
		server := catalogPricingServerSpy(&catalogPricingResolverSpy{})
		created, err := server.Create(callCtx, publicv1.ComputeInstanceCatalogItemsCreateRequest_builder{
			Object: publicv1.ComputeInstanceCatalogItem_builder{
				Metadata: publicv1.Metadata_builder{Name: "output-only-pricing-" + uuid.NewString()}.Build(),
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "pricing-template-id"}.Build(),
				Pricing: publicv1.CatalogItemPricing_builder{
					Status: publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(created.GetObject().GetPricing()).To(BeNil())
	})
})

var _ = Describe("Catalog pricing resolver", func() {
	It("returns current tenant-account rates and omits billing references from public pricing", func() {
		catalogItemID := seedSharedComputeCatalogPricingItem(ctx)
		tenantUSD, tenantEUR := uuid.NewString(), uuid.NewString()
		usdAccount := seedCatalogPricingAccount(ctx, "provider-acct-usd", "USD",
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		eurAccount := seedCatalogPricingAccount(ctx, "provider-acct-eur", "EUR",
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		seedCatalogPricingAssignment(ctx, tenantUSD, usdAccount)
		seedCatalogPricingAssignment(ctx, tenantEUR, eurAccount)
		fake := billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "provider-service-id", Name: "compute_instance",
			Attributes: []billing.PriceableAttribute{{ID: "provider-dimension-id", Name: "instance_type"}},
			Rates: map[string]billingfake.RateCardSpec{
				"USD": {Rows: []billing.RateRow{{DimensionID: "provider-dimension-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
					AttributeValues: []billing.AttributeValue{{Name: "instance_type", Value: "small"}}}}},
				"EUR": {Rows: []billing.RateRow{{DimensionID: "provider-dimension-id", PriceMethod: "QUANTITY", UnitRate: "0.50",
					AttributeValues: []billing.AttributeValue{{Name: "instance_type", Value: "small"}}}}},
			},
		}}})
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(fake.Provider(), nil)).Build()
		Expect(err).ToNot(HaveOccurred())

		usd, err := withCatalogPricingRequest(tenantUSD, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		eur, err := withCatalogPricingRequest(tenantEUR, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(usd.GetObject().GetPricing().GetStatus()).To(Equal(
			publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(usd.GetObject().GetPricing().GetCurrencyCode()).To(Equal("USD"))
		Expect(usd.GetObject().GetPricing().GetComponents()[0].GetAmount()).To(Equal("0.25"))
		Expect(usd.GetObject().GetPricing().GetAsOf()).ToNot(BeNil())
		Expect(eur.GetObject().GetPricing().GetCurrencyCode()).To(Equal("EUR"))
		Expect(eur.GetObject().GetPricing().GetComponents()[0].GetAmount()).To(Equal("0.5"))
		Expect(fake.Count("GetServiceRateCard")).To(Equal(2))
		Expect(fake.Count("ListServiceRateCardCurrencies")).To(BeZero())

		encoded, err := protojson.Marshal(usd.GetObject().GetPricing())
		Expect(err).ToNot(HaveOccurred())
		for _, secret := range []string{"provider-service-id", "provider-dimension-id", "provider-acct-usd",
			"external_billing_account_id", "provider_account_reference"} {
			Expect(string(encoded)).ToNot(ContainSubstring(secret))
		}
	})

	It("discovers the sole current rate-card currency when the account has no currency", func() {
		catalogItemID := seedSharedComputeCatalogPricingItem(ctx)
		tenantID := uuid.NewString()
		accountID := seedCatalogPricingAccount(ctx, "provider-acct-no-currency", "",
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		seedCatalogPricingAssignment(ctx, tenantID, accountID)
		fake := billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "provider-service-id", Name: "compute_instance",
			Attributes: []billing.PriceableAttribute{{ID: "provider-dimension-id", Name: "instance_type"}},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{{
				DimensionID: "provider-dimension-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
				AttributeValues: []billing.AttributeValue{{Name: "instance_type", Value: "small"}},
			}}}},
		}}})
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(fake.Provider(), nil)).Build()
		Expect(err).ToNot(HaveOccurred())

		before := time.Now().UTC()
		got, err := withCatalogPricingRequest(tenantID, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		after := time.Now().UTC()
		pricing := got.GetObject().GetPricing()
		Expect(pricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(pricing.GetCurrencyCode()).To(Equal("USD"))
		Expect(pricing.GetAsOf().AsTime()).To(BeTemporally("~", before, time.Second))
		Expect(pricing.GetAsOf().AsTime()).To(BeTemporally("<=", after))
		Expect(fake.Count("ListServiceRateCardCurrencies")).To(Equal(1))
	})

	It("maps an unsupported component to UNAVAILABLE without a partial price", func() {
		catalogItemID := seedComputeCatalogPricingItem(catalogPricingCallerContext(auth.SharedTenant),
			"unsupported-priced-"+uuid.NewString(), auth.SharedTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Locked: privatev1.InstanceTypeReference_builder{Id: "type-id", Name: "small"}.Build(),
				}.Build(),
				BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
				}.Build(),
			}.Build())
		tenantID := uuid.NewString()
		accountID := seedCatalogPricingAccount(ctx, "provider-acct-unsupported", "USD",
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		seedCatalogPricingAssignment(ctx, tenantID, accountID)
		fake := billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "provider-service-id", Name: "compute_instance", Attributes: []billing.PriceableAttribute{
				{ID: "instance-type-id", Name: "instance_type"}, {ID: "disk-size-id", Name: "boot_disk_size_gib"},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "instance-type-id", PriceMethod: "QUANTITY", UnitRate: "0.25",
					AttributeValues: []billing.AttributeValue{{Name: "instance_type", Value: "small"}}},
				{DimensionID: "disk-size-id", PriceMethod: "FLAT_RATE", UnitRate: "1",
					AttributeValues: []billing.AttributeValue{{Name: "boot_disk_size_gib", Value: "40"}}},
			}}},
		}}})
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(fake.Provider(), nil)).Build()
		Expect(err).ToNot(HaveOccurred())
		got, err := withCatalogPricingRequest(tenantID, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		pricing := got.GetObject().GetPricing()
		Expect(pricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE))
		Expect(pricing.GetComponents()).To(BeEmpty())
		Expect(pricing.GetAsOf()).To(BeNil())
	})

	It("marks priced items UNAVAILABLE without a partial price when the provider adapter could not be built", func() {
		catalogItemID := seedSharedComputeCatalogPricingItem(ctx)
		tenantID := uuid.NewString()
		accountID := seedCatalogPricingAccount(ctx, "provider-acct-no-adapter", "USD",
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE)
		seedCatalogPricingAssignment(ctx, tenantID, accountID)
		unbuilt := billing.NewProvider(billingfake.Key, nil, &billing.Error{Reason: billing.ReasonUnavailable, Op: "load config"})
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(unbuilt, nil)).Build()
		Expect(err).ToNot(HaveOccurred())

		got, err := withCatalogPricingRequest(tenantID, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		pricing := got.GetObject().GetPricing()
		Expect(pricing).ToNot(BeNil())
		Expect(pricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_UNAVAILABLE))
		Expect(pricing.GetCurrencyCode()).To(Equal("USD"))
		Expect(pricing.GetComponents()).To(BeEmpty())
		Expect(pricing.GetAsOf()).To(BeNil())
	})

	It("omits pricing without an assignment or when the assigned account is inactive", func() {
		catalogItemID := seedSharedComputeCatalogPricingItem(ctx)
		inactiveTenant, unassignedTenant := uuid.NewString(), uuid.NewString()
		inactiveAccount := seedCatalogPricingAccount(ctx, "provider-inactive", "USD",
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_INACTIVE)
		seedCatalogPricingAssignment(ctx, inactiveTenant, inactiveAccount)
		fake := billingfake.New(billingfake.Scenario{})
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(fake.Provider(), nil)).Build()
		Expect(err).ToNot(HaveOccurred())

		unassigned, err := withCatalogPricingRequest(unassignedTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(unassigned.GetObject().GetPricing()).To(BeNil())
		inactive, err := withCatalogPricingRequest(inactiveTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(inactive.GetObject().GetPricing()).To(BeNil())
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("omits pricing when billing is disabled without touching the provider", func() {
		id := seedSharedComputeCatalogPricingItem(ctx)
		fake := billingfake.New(billingfake.Scenario{})
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(billing.NewProvider("", fake, nil), nil)).Build()
		Expect(err).ToNot(HaveOccurred())
		got, err := withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: id}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetPricing()).To(BeNil())
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("does not call a configured provider when an item has no metered default values", func() {
		callCtx := catalogPricingCallerContext(testTenant)
		fields := privatev1.ComputeInstanceCatalogItemFields_builder{
			DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{
				Locked: privatev1.DiskImageReference_builder{Id: "image-id", Name: "fedora"}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				StorageTier: privatev1.StorageTierReferenceFieldPolicy_builder{
					Locked: privatev1.StorageTierReference_builder{Id: "tier-id", Name: "fast"}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		id := seedComputeCatalogPricingItem(callCtx, "condition-only-"+uuid.NewString(), testTenant, true, fields)
		fake := billingfake.New(billingfake.Scenario{})
		server, err := NewComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).SetCatalogPricing(testCatalogPricing(fake.Provider(), nil)).Build()
		Expect(err).ToNot(HaveOccurred())
		got, err := withCatalogPricingRequest(testTenant, func(requestCtx context.Context) (
			*publicv1.ComputeInstanceCatalogItemsGetResponse, error) {
			return server.Get(requestCtx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: id}.Build())
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(got.GetObject().GetPricing()).To(BeNil())
		Expect(fake.Calls()).To(BeEmpty())
	})
})

func seedSharedComputeCatalogPricingItem(callCtx context.Context) string {
	admin := auth.ContextWithSubject(callCtx, &auth.Subject{User: "admin", Tenants: auth.AllTenants})
	return seedComputeCatalogPricingItem(admin, "shared-priced-"+uuid.NewString(), auth.SharedTenant, true,
		privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Locked: privatev1.InstanceTypeReference_builder{Id: "type-id", Name: "small"}.Build(),
			}.Build(),
		}.Build())
}

func seedCatalogPricingAccount(callCtx context.Context, providerReference, currency string,
	state privatev1.BillingAccountState) string {
	return createCatalogPricingAccount(callCtx, providerReference, currency, state, nil)
}

// createCatalogPricingAccount stores a system-tenant billing account with the given finalizers, so a test can delete it
// and leave a soft-deleted row behind.
func createCatalogPricingAccount(callCtx context.Context, providerReference, currency string,
	state privatev1.BillingAccountState, finalizers []string) string {
	id := uuid.NewString()
	accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().SetLogger(logger).
		SetTableName("billing_accounts").SetTenancyLogic(billingAccountsTenancy{}).Build()
	Expect(err).ToNot(HaveOccurred())
	name, err := billingAccountName(id)
	Expect(err).ToNot(HaveOccurred())
	status := privatev1.BillingAccountStatus_builder{
		ProviderKey: billingfake.Key, ProviderAccountReference: providerReference, State: state,
		StateObservationTimestamp: timestamppb.Now(),
	}.Build()
	if currency != "" {
		status.SetBaseCurrency(currency)
	}
	admin := auth.ContextWithSubject(callCtx, &auth.Subject{User: "admin", Tenants: auth.AllTenants})
	_, err = accounts.Create().SetObject(privatev1.BillingAccount_builder{
		Id: id, Metadata: privatev1.Metadata_builder{
			Name: name, Tenant: auth.SystemTenant, Creator: "system", Finalizers: finalizers,
		}.Build(),
		Spec: &privatev1.BillingAccountSpec{}, Status: status,
	}.Build()).Do(admin)
	Expect(err).ToNot(HaveOccurred())
	return id
}

func seedCatalogPricingAssignment(callCtx context.Context, tenantID, accountID string) {
	seedCatalogPricingTenant(callCtx, tenantID)
	seedCatalogPricingAssignmentWithState(callCtx, tenantID, accountID,
		privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED)
}

// seedCatalogPricingAssignmentWithState stores an assignment in the given connection state. The tenant must already exist.
func seedCatalogPricingAssignmentWithState(callCtx context.Context, tenantID, accountID string,
	connection privatev1.TenantBillingAssignmentConnectionState) {
	accountName, err := billingAccountName(accountID)
	Expect(err).ToNot(HaveOccurred())
	assignments, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().SetLogger(logger).
		SetTableName("tenant_billing_assignments").SetTenancyLogic(billingAssignmentTenancy{inventory: true}).Build()
	Expect(err).ToNot(HaveOccurred())
	admin := auth.ContextWithSubject(callCtx, &auth.Subject{User: "admin", Tenants: auth.AllTenants})
	_, err = assignments.Create().SetObject(privatev1.TenantBillingAssignment_builder{
		Id: uuid.NewString(),
		Metadata: privatev1.Metadata_builder{
			Name: "assignment-" + uuid.NewString(), Tenant: tenantID, Creator: "system",
			Annotations: map[string]string{"osac.openshift.io/tenant": tenantID},
		}.Build(),
		Spec: privatev1.TenantBillingAssignmentSpec_builder{
			BillingAccount: privatev1.BillingAccountReference_builder{Id: accountID, Name: accountName}.Build(),
		}.Build(),
		Status: privatev1.TenantBillingAssignmentStatus_builder{
			ConnectionState:        connection,
			EffectiveFromTimestamp: timestamppb.New(time.Now().UTC().Truncate(time.Microsecond)),
		}.Build(),
	}.Build()).Do(admin)
	Expect(err).ToNot(HaveOccurred())
}

func seedCatalogPricingTenant(callCtx context.Context, tenantID string) {
	tenants, err := dao.NewGenericDAO[*privatev1.Tenant]().SetLogger(logger).
		SetTenancyLogic(billingAssignmentTenancy{inventory: true}).Build()
	Expect(err).ToNot(HaveOccurred())
	admin := auth.ContextWithSubject(callCtx, &auth.Subject{User: "admin", Tenants: auth.AllTenants})
	_, err = tenants.Create().SetObject(privatev1.Tenant_builder{
		Id: tenantID, Metadata: privatev1.Metadata_builder{Name: tenantID, Tenant: tenantID}.Build(),
	}.Build()).Do(admin)
	Expect(err).ToNot(HaveOccurred())
}
