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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	"google.golang.org/protobuf/proto"
)

const estimateTenant = "price-estimate-tenant"

func ensurePriceEstimateTenant(tenant string) error {
	return tm.Run(context.Background(), func(tx database.Tx) error {
		_, err := tx.Exec(context.Background(),
			`insert into tenants (id, name, tenant, creator, data) values ($1, $1, $1, 'system', '{}') on conflict do nothing`,
			tenant)
		return err
	})
}

func priceEstimateRequestContext(tenant string) context.Context {
	ctx := database.TxManagerIntoContext(context.Background(), tm)
	return auth.ContextWithSubject(ctx, &auth.Subject{
		User: "estimate-user", Tenant: tenant, Tenants: collections.NewSet(tenant),
	})
}

func estimateComputeProvider(rows []billing.RateRow, attributes []billing.PriceableAttribute) billingfake.Scenario {
	return billingfake.Scenario{Services: []billingfake.ServiceSpec{{
		ID: "svc-1", Name: serviceComputeInstance,
		Attributes: attributes,
		Rates:      map[string]billingfake.RateCardSpec{"USD": {Rows: rows}},
	}}}
}

func priceEstimateService(provider *billing.Provider) *PrivatePriceEstimatesServer {
	server, err := NewPrivatePriceEstimatesServer().
		SetLogger(logger).
		SetProvider(provider).
		SetTenancyLogic(tenancy).
		Build()
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	return server
}

func createEstimateCatalogItem(
	tenant string, published bool, customFields ...*privatev1.ComputeInstanceCatalogItemFields,
) *privatev1.ComputeInstanceCatalogItem {
	return createEstimateCatalogItemWithTemplate(tenant, "", "", published, customFields...)
}

// createEstimateCatalogItemWithTemplate links the item to templateID when it is not empty.
// templateTenant selects the template's tenant: a shared template must be referenced with
// the shared tenant explicitly, the way the catalog item server canonicalizes the reference.
func createEstimateCatalogItemWithTemplate(
	tenant, templateTenant, templateID string, published bool, customFields ...*privatev1.ComputeInstanceCatalogItemFields,
) *privatev1.ComputeInstanceCatalogItem {
	var item *privatev1.ComputeInstanceCatalogItem
	fields := privatev1.ComputeInstanceCatalogItemFields_builder{
		InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
			Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
		}.Build(),
	}.Build()
	if len(customFields) > 0 {
		fields = customFields[0]
	}
	var template *privatev1.ComputeInstanceTemplateReference
	if templateID != "" {
		template = privatev1.ComputeInstanceTemplateReference_builder{Id: templateID, Tenant: templateTenant}.Build()
	}
	err := tm.Run(context.Background(), func(tx database.Tx) error {
		seedCtx := database.TxIntoContext(context.Background(), tx)
		items, err := dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		if err != nil {
			return err
		}
		created, err := items.Create().SetObject(privatev1.ComputeInstanceCatalogItem_builder{
			Metadata:  privatev1.Metadata_builder{Name: "estimate-" + uuid.New()[24:], Tenant: tenant}.Build(),
			Template:  template,
			Published: published,
			Fields:    fields,
		}.Build()).Do(seedCtx)
		if err == nil {
			item = created.GetObject()
		}
		return err
	})
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	return item
}

func createEstimateComputeTemplate(tenant string, specDefaults *privatev1.ComputeInstanceTemplateSpecDefaults) string {
	id := uuid.New()
	err := tm.Run(context.Background(), func(tx database.Tx) error {
		seedCtx := database.TxIntoContext(context.Background(), tx)
		templates, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		if err != nil {
			return err
		}
		_, err = templates.Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
			Id: id,
			Metadata: privatev1.Metadata_builder{
				Name: "estimate-compute-template-" + uuid.New()[24:], Tenant: tenant,
			}.Build(),
			Title:        "Price estimate compute template",
			SpecDefaults: specDefaults,
		}.Build()).Do(seedCtx)
		return err
	})
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	return id
}

func createEstimateInstanceType(tenant, id, name string) {
	err := tm.Run(context.Background(), func(tx database.Tx) error {
		seedCtx := database.TxIntoContext(context.Background(), tx)
		types, err := dao.NewGenericDAO[*privatev1.InstanceType]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		if err != nil {
			return err
		}
		_, err = types.Create().SetObject(privatev1.InstanceType_builder{
			Id:       id,
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
			Spec: privatev1.InstanceTypeSpec_builder{
				Vcpus: 4, MemoryGib: 16, State: privatev1.InstanceTypeState_INSTANCE_TYPE_STATE_ACTIVE,
			}.Build(),
		}.Build()).Do(seedCtx)
		return err
	})
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
}

// createEstimateStorageTier commits the tier in its own transaction because the estimate
// resolves it from the request context, which carries no suite transaction. The name must stay
// outside providerQuotaDefaultDimensions: the suite-wide quota trigger on storage_tiers seeds
// the tier's dimension, and its on-conflict insert would block on the suite transaction's
// uncommitted seed row until the suite times out.
func createEstimateStorageTier(tenant, id, name string) {
	err := tm.Run(context.Background(), func(tx database.Tx) error {
		seedCtx := database.TxIntoContext(context.Background(), tx)
		tiers, err := dao.NewGenericDAO[*privatev1.StorageTier]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		if err != nil {
			return err
		}
		_, err = tiers.Create().SetObject(privatev1.StorageTier_builder{
			Id:       id,
			Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
		}.Build()).Do(seedCtx)
		return err
	})
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
}

// estimateInstanceTypeScenario prices the instance-type dimension: "small" at 0.000123 and "worker" at 0.000002.
func estimateInstanceTypeScenario() billingfake.Scenario {
	return billingfake.Scenario{Services: []billingfake.ServiceSpec{{
		ID: "compute-service", Name: serviceComputeInstance,
		Attributes: []billing.PriceableAttribute{{ID: "instance-type", Name: dimensionInstanceType}},
		Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
			{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.000123",
				AttributeValues: []billing.AttributeValue{{Name: dimensionInstanceType, Value: "small"}}},
			{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.000002",
				AttributeValues: []billing.AttributeValue{{Name: dimensionInstanceType, Value: "worker"}}},
		}}},
	}}}
}

// estimateScenarioWithBootSize adds the boot-size dimension: 40 GiB at 0.00002, with no instance-type
// condition, so the row prices the boot line whatever instance type the scenario resolves. The boot
// row joins the card's existing currency, so wrapping a mismatched-card scenario keeps the mismatch.
func estimateScenarioWithBootSize(base billingfake.Scenario) billingfake.Scenario {
	service := base.Services[0]
	service.Attributes = append(service.Attributes, billing.PriceableAttribute{ID: "boot-size", Name: dimensionBootDiskSize})
	card := service.Rates["USD"]
	card.Rows = append(card.Rows,
		billing.RateRow{DimensionID: "boot-size", PriceMethod: "QUANTITY", UnitRate: "0.00002",
			AttributeValues: []billing.AttributeValue{{Name: dimensionBootDiskSize, Value: "40"}}})
	service.Rates["USD"] = card
	base.Services[0] = service
	return base
}

func seedEstimateBillingInterval(tenant, label string) {
	Expect(tm.Run(context.Background(), func(tx database.Tx) error {
		seedCtx := database.TxIntoContext(context.Background(), tx)
		account := seedTenantBillingAccount(seedCtx)
		seedTenantBillingInterval(seedCtx, tenant, account, label, false)
		return nil
	})).To(Succeed())
}

func createEstimateClusterCatalogItem(
	tenant string, customFields ...*privatev1.ClusterCatalogItemFields,
) *privatev1.ClusterCatalogItem {
	var item *privatev1.ClusterCatalogItem
	var fields *privatev1.ClusterCatalogItemFields
	if len(customFields) > 0 {
		fields = customFields[0]
	}
	err := tm.Run(context.Background(), func(tx database.Tx) error {
		seedCtx := database.TxIntoContext(context.Background(), tx)
		templateID := uuid.New()
		templates, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		if err != nil {
			return err
		}
		_, err = templates.Create().SetObject(privatev1.ClusterTemplate_builder{
			Id: templateID,
			Metadata: privatev1.Metadata_builder{
				Name: "estimate-template-" + uuid.New()[24:], Tenant: tenant,
			}.Build(),
			Title: "Price estimate test template",
		}.Build()).Do(seedCtx)
		if err != nil {
			return err
		}
		items, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		if err != nil {
			return err
		}
		created, err := items.Create().SetObject(privatev1.ClusterCatalogItem_builder{
			Metadata:  privatev1.Metadata_builder{Name: "estimate-cluster-" + uuid.New()[24:], Tenant: tenant}.Build(),
			Template:  privatev1.ClusterTemplateReference_builder{Id: templateID}.Build(),
			Published: true,
			Fields:    fields,
		}.Build()).Do(seedCtx)
		if err == nil {
			item = created.GetObject()
		}
		return err
	})
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	return item
}

func priceEstimateReason(err error) string {
	st, ok := status.FromError(err)
	ExpectWithOffset(1, ok).To(BeTrue())
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			return info.GetReason()
		}
	}
	return ""
}

func privatePriceEstimateRequest(tenant, project string, item *privatev1.ComputeInstanceCatalogItem) *privatev1.PriceEstimatesCreateRequest {
	return privatev1.PriceEstimatesCreateRequest_builder{
		TenantId: tenant,
		Configuration: privatev1.PriceEstimateConfiguration_builder{
			Project: project,
			ComputeInstance: privatev1.ComputeInstancePriceEstimate_builder{
				CatalogItem: privatev1.ComputeInstanceCatalogItemReference_builder{Id: item.GetId()}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
}

var _ = Describe("Private PriceEstimates server", func() {
	var (
		fake   *billingfake.Fake
		item   *privatev1.ComputeInstanceCatalogItem
		server *PrivatePriceEstimatesServer
	)

	BeforeEach(func() {
		Expect(ensurePriceEstimateTenant(estimateTenant)).To(Succeed())
		fake = billingfake.New(estimateComputeProvider(
			[]billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.000123"}},
			[]billing.PriceableAttribute{{ID: "dim-1", Name: dimensionInstanceType}},
		))
		server = priceEstimateService(fake.Provider())
		item = createEstimateCatalogItem(estimateTenant, true)
	})

	It("returns a complete estimate using the assigned account and the provider's single current currency", func() {
		item = createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
			}.Build(),
		}.Build())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateComputeProvider(
			[]billing.RateRow{{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.000123"}},
			[]billing.PriceableAttribute{{ID: "dim-1", Name: dimensionInstanceType}},
		)))
		server = priceEstimateService(fake.Provider())
		var account string
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			seedCtx := database.TxIntoContext(context.Background(), tx)
			account = seedTenantBillingAccount(seedCtx)
			seedTenantBillingInterval(seedCtx, estimateTenant, account, "price-estimate", false)
			return nil
		})).To(Succeed())
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(err).NotTo(HaveOccurred())
		estimate := response.GetObject()
		Expect(estimate.GetCurrencyCode()).To(Equal("USD"))
		Expect(estimate.GetStatus()).To(Equal(privatev1.PriceEstimateStatus_PRICE_ESTIMATE_STATUS_CURRENT))
		Expect(estimate.GetComponents()).To(HaveLen(2))
		Expect(estimate.GetComponents()[0].GetService()).To(Equal(serviceComputeInstance))
		Expect(estimate.GetComponents()[0].GetDescription()).To(Equal("small"))
		Expect(estimate.GetComponents()[0].GetRateAmount()).To(Equal("0.000123"))
		Expect(estimate.GetComponents()[0].GetRateUnit()).To(Equal("second"))
		Expect(estimate.GetComponents()[0].GetHourlyAmount()).To(Equal("0.4428"))
		Expect(estimate.GetComponents()[0].GetMonthlyAmount()).To(Equal("323.244"))
		Expect(estimate.GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
		Expect(estimate.GetComponents()[1].GetRateAmount()).To(Equal("0.00002"))
		Expect(estimate.GetComponents()[1].GetHourlyAmount()).To(Equal("0.072"))
		Expect(estimate.GetComponents()[1].GetMonthlyAmount()).To(Equal("52.56"))
		Expect(estimate.GetHourlyAmount()).To(Equal("0.5148"))
		Expect(estimate.GetMonthlyAmount()).To(Equal("375.804"))
		Expect(fake.Count("ListServiceRateCardCurrencies")).To(Equal(1))
	})

	It("prices node count for every node set and bare-metal type only for physical workers", func() {
		tenant := "estimate-cluster-" + uuid.New()
		Expect(ensurePriceEstimateTenant(tenant)).To(Succeed())
		item := createEstimateClusterCatalogItem(tenant)
		fake = billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "cluster-service", Name: serviceCluster,
			Attributes: []billing.PriceableAttribute{
				{ID: "node-count", Name: dimensionNodeCount},
				{ID: "baremetal-type", Name: dimensionBaremetalInstanceType},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "node-count", PriceMethod: "QUANTITY", UnitRate: "0.000001"},
				{DimensionID: "node-count", PriceMethod: "QUANTITY", UnitRate: "0.000005",
					AttributeValues: []billing.AttributeValue{
						{Name: dimensionNodeCount, Value: "2"},
						{Name: dimensionBaremetalInstanceType, Value: "metal"},
					}},
				{DimensionID: "baremetal-type", PriceMethod: "QUANTITY", UnitRate: "0.000004",
					AttributeValues: []billing.AttributeValue{
						{Name: dimensionNodeCount, Value: "2"},
						{Name: dimensionBaremetalInstanceType, Value: "metal"},
					}},
			}}},
		}}})
		server = priceEstimateService(fake.Provider())
		var account string
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			seedCtx := database.TxIntoContext(context.Background(), tx)
			account = seedTenantBillingAccount(seedCtx)
			seedTenantBillingInterval(seedCtx, tenant, account, "cluster-estimate", false)
			return nil
		})).To(Succeed())

		request := privatev1.PriceEstimatesCreateRequest_builder{
			TenantId: tenant,
			Configuration: privatev1.PriceEstimateConfiguration_builder{
				Cluster: privatev1.ClusterPriceEstimate_builder{
					CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: item.GetId()}.Build(),
					NodeSets: map[string]*privatev1.ClusterNodeSet{
						"workers": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(3),
							VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
								InstanceType: privatev1.InstanceTypeReference_builder{Name: "worker"}.Build(),
							}.Build(),
						}.Build(),
						"metal": privatev1.ClusterNodeSet_builder{
							Size: proto.Int32(2),
							BareMetal: privatev1.ClusterBareMetalWorkers_builder{
								InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Name: "metal"}.Build(),
							}.Build(),
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build()
		response, err := billingRPC(priceEstimateRequestContext(tenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		estimate := response.GetObject()
		Expect(estimate.GetCurrencyCode()).To(Equal("USD"))
		Expect(estimate.GetComponents()).To(HaveLen(3))
		Expect(estimate.GetComponents()[0].GetDescription()).To(Equal("metal (2 nodes)"))
		Expect(estimate.GetComponents()[0].GetRateAmount()).To(Equal("0.000005"))
		Expect(estimate.GetComponents()[1].GetDescription()).To(Equal("metal (metal)"))
		Expect(estimate.GetComponents()[1].GetRateAmount()).To(Equal("0.000004"))
		Expect(estimate.GetComponents()[2].GetDescription()).To(Equal("workers (3 nodes)"))
		Expect(estimate.GetComponents()[2].GetRateAmount()).To(Equal("0.000001"))
		Expect(estimate.GetHourlyAmount()).To(Equal("0.036"))
		Expect(estimate.GetMonthlyAmount()).To(Equal("26.28"))
	})

	It("uses locked node sets when omitted and requires editable node sets explicitly", func() {
		tenant := "estimate-locked-cluster-" + uuid.New()
		Expect(ensurePriceEstimateTenant(tenant)).To(Succeed())
		lockedNodeSets := privatev1.ClusterNodeSetMap_builder{
			Items: map[string]*privatev1.ClusterCatalogNodeSet{
				"workers": privatev1.ClusterCatalogNodeSet_builder{
					Size: 2,
					VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
						InstanceType: privatev1.InstanceTypeReference_builder{Name: "worker"}.Build(),
					}.Build(),
				}.Build(),
			},
		}.Build()
		lockedItem := createEstimateClusterCatalogItem(tenant, privatev1.ClusterCatalogItemFields_builder{
			NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{Locked: lockedNodeSets}.Build(),
		}.Build())
		editableItem := createEstimateClusterCatalogItem(tenant, privatev1.ClusterCatalogItemFields_builder{
			NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
				Editable: privatev1.EditableClusterNodeSetMap_builder{}.Build(),
			}.Build(),
		}.Build())
		fake = billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "cluster-service", Name: serviceCluster,
			Attributes: []billing.PriceableAttribute{
				{ID: "node-count", Name: dimensionNodeCount},
				{ID: "baremetal-type", Name: dimensionBaremetalInstanceType},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "node-count", PriceMethod: "QUANTITY", UnitRate: "0.000001"},
			}}},
		}}})
		server = priceEstimateService(fake.Provider())
		var account string
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			seedCtx := database.TxIntoContext(context.Background(), tx)
			account = seedTenantBillingAccount(seedCtx)
			seedTenantBillingInterval(seedCtx, tenant, account, "locked-cluster-estimate", false)
			return nil
		})).To(Succeed())

		request := privatev1.PriceEstimatesCreateRequest_builder{
			TenantId: tenant,
			Configuration: privatev1.PriceEstimateConfiguration_builder{
				Cluster: privatev1.ClusterPriceEstimate_builder{
					CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: lockedItem.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		response, err := billingRPC(priceEstimateRequestContext(tenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(1))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("workers (2 nodes)"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000001"))

		typeID := uuid.New()
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			seedCtx := database.TxIntoContext(context.Background(), tx)
			object := bareMetalInstanceTypeFixture(typeID)
			object.GetMetadata().SetName("metal")
			types, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().
				SetLogger(logger).SetTenancyLogic(tenancy).Build()
			if err != nil {
				return err
			}
			_, err = types.Create().SetObject(object).Do(seedCtx)
			return err
		})).To(Succeed())
		bareMetalItem := createEstimateClusterCatalogItem(tenant, privatev1.ClusterCatalogItemFields_builder{
			NodeSets: privatev1.ClusterNodeSetMapPolicy_builder{
				Locked: privatev1.ClusterNodeSetMap_builder{Items: map[string]*privatev1.ClusterCatalogNodeSet{
					"metal": privatev1.ClusterCatalogNodeSet_builder{
						Size: 2,
						BareMetal: privatev1.ClusterBareMetalWorkers_builder{
							InstanceType: privatev1.BareMetalInstanceTypeReference_builder{Id: typeID}.Build(),
						}.Build(),
					}.Build(),
				}}.Build(),
			}.Build(),
		}.Build())
		bareMetalRates := billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "cluster-service", Name: serviceCluster,
			Attributes: []billing.PriceableAttribute{
				{ID: "node-count", Name: dimensionNodeCount},
				{ID: "baremetal-type", Name: dimensionBaremetalInstanceType},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "node-count", PriceMethod: "QUANTITY", UnitRate: "0.000005",
					AttributeValues: []billing.AttributeValue{
						{Name: dimensionNodeCount, Value: "2"},
						{Name: dimensionBaremetalInstanceType, Value: "metal"},
					}},
				{DimensionID: "baremetal-type", PriceMethod: "QUANTITY", UnitRate: "0.000004",
					AttributeValues: []billing.AttributeValue{
						{Name: dimensionNodeCount, Value: "2"},
						{Name: dimensionBaremetalInstanceType, Value: "metal"},
					}},
			}}},
		}}}
		fake = billingfake.New(bareMetalRates)
		server = priceEstimateService(fake.Provider())
		bareMetalRequest := privatev1.PriceEstimatesCreateRequest_builder{
			TenantId: tenant,
			Configuration: privatev1.PriceEstimateConfiguration_builder{
				Cluster: privatev1.ClusterPriceEstimate_builder{
					CatalogItem: privatev1.ClusterCatalogItemReference_builder{Id: bareMetalItem.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		response, err = billingRPC(priceEstimateRequestContext(tenant), server.Create, bareMetalRequest)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("metal (2 nodes)"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000005"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("metal (metal)"))
		Expect(response.GetObject().GetComponents()[1].GetRateAmount()).To(Equal("0.000004"))

		request.GetConfiguration().GetCluster().SetCatalogItem(
			privatev1.ClusterCatalogItemReference_builder{Id: editableItem.GetId()}.Build())
		response, err = billingRPC(priceEstimateRequestContext(tenant), server.Create, request)
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(Equal("cluster.node_sets must be explicit"))
	})

	It("uses default additional disks only when the list wrapper is omitted", func() {
		tenant := "estimate-default-disks-" + uuid.New()
		Expect(ensurePriceEstimateTenant(tenant)).To(Succeed())
		fields := privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
			}.Build(),
			AdditionalDisks: privatev1.ComputeInstanceDiskListFieldPolicy_builder{
				Editable: privatev1.EditableComputeInstanceDiskList_builder{
					DefaultValue: privatev1.ComputeInstanceDiskList_builder{
						Items: []*privatev1.ComputeInstanceDisk{{SizeGib: proto.Int32(50)}},
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build()
		item = createEstimateCatalogItem(tenant, true, fields)
		fake = billingfake.New(estimateScenarioWithBootSize(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "compute-service", Name: serviceComputeInstance,
			Attributes: []billing.PriceableAttribute{
				{ID: "instance-type", Name: dimensionInstanceType},
				{ID: "disk-size", Name: dimensionAdditionalDiskSize},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.000123",
					AttributeValues: []billing.AttributeValue{{Name: dimensionInstanceType, Value: "small"}}},
				{DimensionID: "disk-size", PriceMethod: "QUANTITY", UnitRate: "0.000234",
					AttributeValues: []billing.AttributeValue{{Name: dimensionAdditionalDiskSize, Value: "50"}}},
			}}},
		}}}))
		server = priceEstimateService(fake.Provider())
		var account string
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			seedCtx := database.TxIntoContext(context.Background(), tx)
			account = seedTenantBillingAccount(seedCtx)
			seedTenantBillingInterval(seedCtx, tenant, account, "default-disks-estimate", false)
			return nil
		})).To(Succeed())

		request := privatePriceEstimateRequest(tenant, "", item)
		response, err := billingRPC(priceEstimateRequestContext(tenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(3))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
		Expect(response.GetObject().GetComponents()[2].GetDescription()).To(Equal("additional disk 50 GiB"))

		request.GetConfiguration().GetComputeInstance().SetAdditionalDisks(
			privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{}}.Build())
		response, err = billingRPC(priceEstimateRequestContext(tenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("small"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
	})

	It("uses the editable catalog default instance type when the VM omits it", func() {
		createEstimateInstanceType(estimateTenant, "type-small-id", "small")
		item := createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Editable: privatev1.EditableInstanceTypeReferenceField_builder{
					DefaultValue: privatev1.InstanceTypeReference_builder{Id: "type-small-id", Name: "small"}.Build(),
				}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
			}.Build(),
		}.Build())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateInstanceTypeScenario()))
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "editable-default-estimate")

		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("small"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000123"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
	})

	It("prefers an explicit instance type over the editable catalog default", func() {
		createEstimateInstanceType(estimateTenant, "type-small-id", "small")
		createEstimateInstanceType(estimateTenant, "type-worker-id", "worker")
		item := createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Editable: privatev1.EditableInstanceTypeReferenceField_builder{
					DefaultValue: privatev1.InstanceTypeReference_builder{Id: "type-small-id", Name: "small"}.Build(),
				}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
			}.Build(),
		}.Build())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateInstanceTypeScenario()))
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "explicit-override-estimate")

		request := privatePriceEstimateRequest(estimateTenant, "", item)
		request.GetConfiguration().GetComputeInstance().SetInstanceType(
			privatev1.InstanceTypeReference_builder{Name: "worker", Tenant: estimateTenant}.Build())
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("worker"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000002"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
	})

	It("uses a shared linked template default when the catalog instance type policy is absent", func() {
		createEstimateInstanceType(auth.SharedTenant, "shared-type-small-id", "small")
		templateID := createEstimateComputeTemplate(auth.SharedTenant,
			privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{Id: "shared-type-small-id"}.Build(),
			}.Build())
		item := createEstimateCatalogItemWithTemplate(estimateTenant, auth.SharedTenant, templateID, true,
			privatev1.ComputeInstanceCatalogItemFields_builder{
				BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
				}.Build(),
			}.Build())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateInstanceTypeScenario()))
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "template-default-estimate")

		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("small"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000123"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
	})

	It("uses the catalog instance type policy over the linked template default", func() {
		createEstimateInstanceType(estimateTenant, "type-small-id", "small")
		createEstimateInstanceType(auth.SharedTenant, "shared-type-worker-id", "worker")
		templateID := createEstimateComputeTemplate(auth.SharedTenant,
			privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{Id: "shared-type-worker-id"}.Build(),
			}.Build())
		item := createEstimateCatalogItemWithTemplate(estimateTenant, auth.SharedTenant, templateID, true,
			privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Editable: privatev1.EditableInstanceTypeReferenceField_builder{
						DefaultValue: privatev1.InstanceTypeReference_builder{Id: "type-small-id", Name: "small"}.Build(),
					}.Build(),
				}.Build(),
				BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
				}.Build(),
			}.Build())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateInstanceTypeScenario()))
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "policy-over-template-estimate")

		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("small"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000123"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
	})

	It("uses the linked template instance type when an editable policy has no default", func() {
		createEstimateInstanceType(estimateTenant, "type-small-id", "small")
		templateID := createEstimateComputeTemplate(estimateTenant,
			privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{Id: "type-small-id"}.Build(),
			}.Build())
		item := createEstimateCatalogItemWithTemplate(estimateTenant, "", templateID, true,
			privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Editable: privatev1.EditableInstanceTypeReferenceField_builder{}.Build(),
				}.Build(),
				BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
				}.Build(),
			}.Build())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateInstanceTypeScenario()))
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "empty-policy-template-estimate")

		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("small"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000123"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
	})

	It("resolves an ID-only instance type when its tenant is the shared tenant", func() {
		typeID := uuid.New()
		createEstimateInstanceType(auth.SharedTenant, typeID, "shared-small")
		item := createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Editable: privatev1.EditableInstanceTypeReferenceField_builder{}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
			}.Build(),
		}.Build())
		scenario := estimateScenarioWithBootSize(estimateInstanceTypeScenario())
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: append(scenario.Services[0].Rates["USD"].Rows,
			billing.RateRow{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.000007",
				AttributeValues: []billing.AttributeValue{{Name: dimensionInstanceType, Value: "shared-small"}}})}
		fake = billingfake.New(scenario)
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "shared-explicit-type-estimate")

		request := privatePriceEstimateRequest(estimateTenant, "", item)
		request.GetConfiguration().GetComputeInstance().SetInstanceType(
			privatev1.InstanceTypeReference_builder{Id: typeID, Tenant: auth.SharedTenant}.Build())
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetObject().GetComponents()).To(HaveLen(2))
		Expect(response.GetObject().GetComponents()[0].GetDescription()).To(Equal("shared-small"))
		Expect(response.GetObject().GetComponents()[0].GetRateAmount()).To(Equal("0.000007"))
		Expect(response.GetObject().GetComponents()[1].GetDescription()).To(Equal("boot disk 40 GiB"))
	})

	It("rejects an ID-only instance type that selects another tenant before contacting the provider", func() {
		otherTenant := "estimate-foreign-" + uuid.New()
		Expect(ensurePriceEstimateTenant(otherTenant)).To(Succeed())
		typeID := uuid.New()
		createEstimateInstanceType(otherTenant, typeID, "foreign-small")
		item := createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Editable: privatev1.EditableInstanceTypeReferenceField_builder{}.Build(),
			}.Build(),
		}.Build())
		scenario := estimateInstanceTypeScenario()
		scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{Rows: append(scenario.Services[0].Rates["USD"].Rows,
			billing.RateRow{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.000009",
				AttributeValues: []billing.AttributeValue{{Name: dimensionInstanceType, Value: "foreign-small"}}})}
		fake = billingfake.New(scenario)
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "foreign-type-estimate")

		request := privatePriceEstimateRequest(estimateTenant, "", item)
		request.GetConfiguration().GetComputeInstance().SetInstanceType(
			privatev1.InstanceTypeReference_builder{Id: typeID, Tenant: otherTenant}.Build())
		admin := auth.ContextWithSubject(database.TxManagerIntoContext(context.Background(), tm), &auth.Subject{
			User: "estimate-admin", Tenant: estimateTenant, Tenants: auth.AllTenants,
		})
		response, err := billingRPC(admin, server.Create, request)
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(Equal(
			"reference tenant must be the estimate tenant or the shared tenant"))
		Expect(fake.Calls()).To(BeEmpty())

		// A name does not skip the tenant check, and it is not looked up.
		request.GetConfiguration().GetComputeInstance().SetInstanceType(
			privatev1.InstanceTypeReference_builder{Name: "foreign-small", Tenant: otherTenant}.Build())
		response, err = billingRPC(admin, server.Create, request)
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(Equal(
			"reference tenant must be the estimate tenant or the shared tenant"))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("prices boot disk and additional disk size with image and tier as match conditions", func() {
		tenant := "estimate-shaped-" + uuid.New()
		Expect(ensurePriceEstimateTenant(tenant)).To(Succeed())
		item := createEstimateCatalogItem(tenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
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
				SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
				StorageTier: privatev1.StorageTierReferenceFieldPolicy_builder{
					Locked: privatev1.StorageTierReference_builder{Id: "tier-id", Name: "fast"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		match := []billing.AttributeValue{
			{Name: dimensionInstanceType, Value: "small"},
			{Name: dimensionImage, Value: "fedora"},
			{Name: dimensionBootDiskSize, Value: "40"},
			{Name: dimensionBootDiskStorageTier, Value: "fast"},
		}
		fake = billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "compute-service", Name: serviceComputeInstance,
			Attributes: []billing.PriceableAttribute{
				{ID: "instance-type", Name: dimensionInstanceType},
				{ID: "image", Name: dimensionImage},
				{ID: "boot-size", Name: dimensionBootDiskSize},
				{ID: "boot-tier", Name: dimensionBootDiskStorageTier},
				{ID: "disk-size", Name: dimensionAdditionalDiskSize},
				{ID: "disk-tier", Name: dimensionAdditionalStorageTier},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.0001", AttributeValues: match},
				{DimensionID: "boot-size", PriceMethod: "QUANTITY", UnitRate: "0.00002", AttributeValues: match},
				{DimensionID: "disk-size", PriceMethod: "QUANTITY", UnitRate: "0.00003", AttributeValues: append(
					append([]billing.AttributeValue{}, match...),
					billing.AttributeValue{Name: dimensionAdditionalDiskSize, Value: "100"},
					billing.AttributeValue{Name: dimensionAdditionalStorageTier, Value: "fast"},
				)},
			}}},
		}}})
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(tenant, "shaped-estimate")

		request := privatePriceEstimateRequest(tenant, "", item)
		request.GetConfiguration().GetComputeInstance().SetAdditionalDisks(
			privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
				privatev1.ComputeInstanceDisk_builder{
					SizeGib: proto.Int32(100), StorageTier: privatev1.StorageTierReference_builder{Name: "fast"}.Build(),
				}.Build(),
			}}.Build())
		response, err := billingRPC(priceEstimateRequestContext(tenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		components := response.GetObject().GetComponents()
		Expect(components).To(HaveLen(3))
		Expect(components[0].GetDescription()).To(Equal("small"))
		Expect(components[0].GetRateAmount()).To(Equal("0.0001"))
		Expect(components[1].GetDescription()).To(Equal("boot disk 40 GiB"))
		Expect(components[1].GetRateAmount()).To(Equal("0.00002"))
		Expect(components[2].GetDescription()).To(Equal("additional disk 100 GiB"))
		Expect(components[2].GetRateAmount()).To(Equal("0.00003"))
		Expect(response.GetObject().GetHourlyAmount()).To(Equal("0.54"))
		Expect(response.GetObject().GetMonthlyAmount()).To(Equal("394.2"))
	})

	It("rejects an omitted instance type without a policy or template default before contacting the provider", func() {
		templateID := createEstimateComputeTemplate(estimateTenant,
			privatev1.ComputeInstanceTemplateSpecDefaults_builder{}.Build())
		item := createEstimateCatalogItemWithTemplate(estimateTenant, "", templateID, true,
			privatev1.ComputeInstanceCatalogItemFields_builder{}.Build())
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(Equal("compute_instance.instance_type must be explicit"))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("rejects an estimate whose boot size stays unresolved before contacting the provider", func() {
		item := createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				SizeGib: privatev1.Int32FieldPolicy_builder{
					Editable: privatev1.EditableInt32Field_builder{}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		fake = billingfake.New(estimateScenarioWithBootSize(estimateInstanceTypeScenario()))
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "unresolved-boot-size-estimate")

		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(Equal("compute_instance.boot_disk.size_gib must be set"))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("resolves an ID-only additional-disk storage tier in the shared tenant", func() {
		createEstimateStorageTier(auth.SharedTenant, "shared-tier-id", "estimate-fast")
		item := createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
			InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
				Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
			}.Build(),
			BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
				SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
			}.Build(),
		}.Build())
		match := []billing.AttributeValue{
			{Name: dimensionInstanceType, Value: "small"},
			{Name: dimensionBootDiskSize, Value: "40"},
		}
		fake = billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "compute-service", Name: serviceComputeInstance,
			Attributes: []billing.PriceableAttribute{
				{ID: "instance-type", Name: dimensionInstanceType},
				{ID: "boot-size", Name: dimensionBootDiskSize},
				{ID: "disk-size", Name: dimensionAdditionalDiskSize},
				{ID: "disk-tier", Name: dimensionAdditionalStorageTier},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.0001", AttributeValues: match},
				{DimensionID: "boot-size", PriceMethod: "QUANTITY", UnitRate: "0.00002", AttributeValues: match},
				{DimensionID: "disk-size", PriceMethod: "QUANTITY", UnitRate: "0.00003", AttributeValues: append(
					append([]billing.AttributeValue{}, match...),
					billing.AttributeValue{Name: dimensionAdditionalDiskSize, Value: "100"},
					billing.AttributeValue{Name: dimensionAdditionalStorageTier, Value: "estimate-fast"},
				)},
			}}},
		}}})
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "shared-tier-estimate")

		request := privatePriceEstimateRequest(estimateTenant, "", item)
		request.GetConfiguration().GetComputeInstance().SetAdditionalDisks(
			privatev1.ComputeInstanceDiskList_builder{Items: []*privatev1.ComputeInstanceDisk{
				privatev1.ComputeInstanceDisk_builder{
					SizeGib: proto.Int32(100), StorageTier: privatev1.StorageTierReference_builder{Id: "shared-tier-id"}.Build(),
				}.Build(),
			}}.Build())
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create, request)
		Expect(err).NotTo(HaveOccurred())
		components := response.GetObject().GetComponents()
		Expect(components).To(HaveLen(3))
		Expect(components[2].GetDescription()).To(Equal("additional disk 100 GiB"))
		Expect(components[2].GetRateAmount()).To(Equal("0.00003"))
	})

	It("resolves an ID-only boot storage tier inherited from the template", func() {
		createEstimateInstanceType(estimateTenant, "type-small-id", "small")
		createEstimateStorageTier(auth.SharedTenant, "shared-tier-id", "estimate-fast")
		templateID := createEstimateComputeTemplate(estimateTenant,
			privatev1.ComputeInstanceTemplateSpecDefaults_builder{
				InstanceType: privatev1.InstanceTypeReference_builder{Id: "type-small-id"}.Build(),
				BootDisk: privatev1.ComputeInstanceDisk_builder{
					SizeGib:     proto.Int32(40),
					StorageTier: privatev1.StorageTierReference_builder{Id: "shared-tier-id"}.Build(),
				}.Build(),
			}.Build())
		item := createEstimateCatalogItemWithTemplate(estimateTenant, "", templateID, true,
			privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Editable: privatev1.EditableInstanceTypeReferenceField_builder{}.Build(),
				}.Build(),
			}.Build())
		match := []billing.AttributeValue{
			{Name: dimensionInstanceType, Value: "small"},
			{Name: dimensionBootDiskSize, Value: "40"},
			{Name: dimensionBootDiskStorageTier, Value: "estimate-fast"},
		}
		fake = billingfake.New(billingfake.Scenario{Services: []billingfake.ServiceSpec{{
			ID: "compute-service", Name: serviceComputeInstance,
			Attributes: []billing.PriceableAttribute{
				{ID: "instance-type", Name: dimensionInstanceType},
				{ID: "boot-size", Name: dimensionBootDiskSize},
				{ID: "boot-tier", Name: dimensionBootDiskStorageTier},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {Rows: []billing.RateRow{
				{DimensionID: "instance-type", PriceMethod: "QUANTITY", UnitRate: "0.0001", AttributeValues: match},
				{DimensionID: "boot-size", PriceMethod: "QUANTITY", UnitRate: "0.00002", AttributeValues: match},
			}}},
		}}})
		server = priceEstimateService(fake.Provider())
		seedEstimateBillingInterval(estimateTenant, "shared-boot-tier-estimate")

		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(err).NotTo(HaveOccurred())
		components := response.GetObject().GetComponents()
		Expect(components).To(HaveLen(2))
		Expect(components[1].GetDescription()).To(Equal("boot disk 40 GiB"))
		Expect(components[1].GetRateAmount()).To(Equal("0.00002"))
	})

	It("rejects BMaaS before contacting the provider", func() {
		request := privatev1.PriceEstimatesCreateRequest_builder{
			TenantId: estimateTenant,
			Configuration: privatev1.PriceEstimateConfiguration_builder{
				BareMetalInstance: &emptypb.Empty{},
			}.Build(),
		}.Build()
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create, request)
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(priceEstimateReason(err)).To(Equal("UNSUPPORTED_SERVICE"))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("reports disabled billing before attempting provider access", func() {
		disabled := priceEstimateService(billing.NewProvider("", nil, nil))
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), disabled.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
		Expect(priceEstimateReason(err)).To(Equal(billingNotConfiguredReason))
	})

	DescribeTable("returns a failed precondition without a partial estimate for incomplete pricing outcomes",
		func(scenario billingfake.Scenario, reason string) {
			fake = billingfake.New(estimateScenarioWithBootSize(scenario))
			server = priceEstimateService(fake.Provider())
			var account string
			Expect(tm.Run(context.Background(), func(tx database.Tx) error {
				seedCtx := database.TxIntoContext(context.Background(), tx)
				account = seedTenantBillingAccount(seedCtx)
				seedTenantBillingInterval(seedCtx, estimateTenant, account, "estimate-outcome", false)
				return nil
			})).To(Succeed())

			item = createEstimateCatalogItem(estimateTenant, true, privatev1.ComputeInstanceCatalogItemFields_builder{
				InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
					Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
				}.Build(),
				BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
					SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
				}.Build(),
			}.Build())
			response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
				privatePriceEstimateRequest(estimateTenant, "", item))
			Expect(response).To(BeNil())
			Expect(status.Code(err)).To(Equal(codes.FailedPrecondition))
			Expect(priceEstimateReason(err)).To(Equal(reason))
			Expect(fake.Calls()).NotTo(BeEmpty())
		},
		Entry("missing dimension coverage", estimateComputeProvider(nil, nil), "BILLING_COVERAGE_GAP"),
		Entry("ambiguous matching rates", estimateComputeProvider([]billing.RateRow{
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.000123"},
			{DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.000456"},
		}, []billing.PriceableAttribute{{ID: "dim-1", Name: dimensionInstanceType}}), "BILLING_RATE_AMBIGUOUS"),
		Entry("unsupported rate shape", estimateComputeProvider([]billing.RateRow{{
			DimensionID: "dim-1", PriceMethod: "FLAT_RATE", UnitRate: "10",
		}}, []billing.PriceableAttribute{{ID: "dim-1", Name: dimensionInstanceType}}), "BILLING_RATE_SHAPE_UNSUPPORTED"),
		Entry("provider outage", func() billingfake.Scenario {
			scenario := estimateComputeProvider([]billing.RateRow{{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.000123",
			}}, []billing.PriceableAttribute{{ID: "dim-1", Name: dimensionInstanceType}})
			scenario.Failures = map[string]billingfake.Failure{
				"FindServiceByName": {Reason: billing.ReasonUnavailable, Retryable: true},
			}
			return scenario
		}(), "BILLING_COVERAGE_UNAVAILABLE"),
		Entry("rate-card currency mismatch", func() billingfake.Scenario {
			scenario := estimateComputeProvider([]billing.RateRow{{
				DimensionID: "dim-1", PriceMethod: "QUANTITY", UnitRate: "0.000123",
			}}, []billing.PriceableAttribute{{ID: "dim-1", Name: dimensionInstanceType}})
			scenario.Services[0].Rates["USD"] = billingfake.RateCardSpec{
				Currency: "EUR", Rows: scenario.Services[0].Rates["USD"].Rows,
			}
			return scenario
		}(), "BILLING_CURRENCY_MISMATCH"),
	)

	It("rejects a hidden catalog item before contacting the provider", func() {
		Expect(ensurePriceEstimateTenant("other-price-estimate-tenant")).To(Succeed())
		other := createEstimateCatalogItem("other-price-estimate-tenant", true)
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", other))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("rejects a soft-deleted catalog item before contacting the provider", func() {
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			_, err := tx.Exec(context.Background(),
				`update compute_instance_catalog_items set deletion_timestamp = now() where id = $1`, item.GetId())
			return err
		})).To(Succeed())
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), server.Create,
			privatePriceEstimateRequest(estimateTenant, "", item))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(status.Convert(err).Message()).To(Equal("selected catalog item is not visible"))
		Expect(fake.Calls()).To(BeEmpty())
	})

	It("rejects an unauthorized project before contacting the provider", func() {
		visibility, err := auth.NewVisibility().AddVisibleProject(estimateTenant, "visible").Build()
		Expect(err).NotTo(HaveOccurred())
		restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
		restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).Return(visibility, nil).AnyTimes()
		restrictedServer, err := NewPrivatePriceEstimatesServer().
			SetLogger(logger).
			SetProvider(fake.Provider()).
			SetTenancyLogic(restrictedTenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())
		var account string
		Expect(tm.Run(context.Background(), func(tx database.Tx) error {
			seedCtx := database.TxIntoContext(context.Background(), tx)
			account = seedTenantBillingAccount(seedCtx)
			seedTenantBillingInterval(seedCtx, estimateTenant, account, "price-estimate", false)
			return nil
		})).To(Succeed())
		response, err := billingRPC(priceEstimateRequestContext(estimateTenant), restrictedServer.Create,
			privatePriceEstimateRequest(estimateTenant, "unavailable-project", item))
		Expect(response).To(BeNil())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(fake.Calls()).To(BeEmpty())
	})
})
