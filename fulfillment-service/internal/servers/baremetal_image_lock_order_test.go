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

package servers

import (
	"context"
	"errors"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Bare metal image request ordering", func() {
	It("allows VM creation, catalog creation, and template updates to finish together", func(specCtx SpecContext) {
		fixture := newComputeImageRaceFixture()
		otherImage := imageRaceID + "-z"
		images := fixtureDAO[*privatev1.DiskImage]()
		_, err := images.Create().SetObject(privatev1.DiskImage_builder{
			Id:       otherImage,
			Metadata: privatev1.Metadata_builder{Name: otherImage, Tenant: auth.SharedTenant}.Build(),
			Spec: privatev1.DiskImageSpec_builder{
				Architecture: []privatev1.Architecture{privatev1.Architecture_ARCHITECTURE_AMD64},
				SourceRef:    "oci://example.test/other", Lifecycle: privatev1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE,
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		for _, id := range []string{"race-baremetal-old", "race-baremetal-new"} {
			Expect(createTestBareMetalInstanceType(ctx, id)).To(Succeed())
		}
		baremetalTemplate := "race_baremetal_template"
		_, err = fixtureDAO[*privatev1.BareMetalInstanceTemplate]().Create().SetObject(privatev1.BareMetalInstanceTemplate_builder{
			Id: baremetalTemplate, Title: "Race template",
			Metadata:     privatev1.Metadata_builder{Name: "race-baremetal-template", Tenant: testTenant}.Build(),
			InstanceType: bareMetalInstanceTypeReference("race-baremetal-old"),
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())
		for i, image := range []string{imageRaceID, otherImage} {
			id := fmt.Sprintf("race-baremetal-catalog-%d", i)
			_, err = fixtureDAO[*privatev1.BareMetalInstanceCatalogItem]().Create().SetObject(privatev1.BareMetalInstanceCatalogItem_builder{
				Id: id, Title: id, Metadata: privatev1.Metadata_builder{Name: id, Tenant: testTenant}.Build(),
				Template: privatev1.BareMetalInstanceTemplateReference_builder{Id: baremetalTemplate}.Build(),
				Fields: privatev1.BareMetalInstanceCatalogItemFields_builder{
					DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{Locked: privatev1.DiskImageReference_builder{Id: image, Tenant: auth.SharedTenant}.Build()}.Build(),
				}.Build(),
			}.Build()).Do(ctx)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(seedComputeCatalogItemTemplate(ctx, testTenant, "", "image-cycle-template")).To(Succeed())
		computeCatalog, err := NewPrivateComputeInstanceCatalogItemsServer().SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		baremetalTemplates, err := NewPrivateBareMetalInstanceTemplatesServer().SetLogger(logger).SetAttributionLogic(attribution).SetTenancyLogic(tenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		commitImageRaceFixture()

		raceCtx, cancel := context.WithTimeout(specCtx, 30*time.Second)
		defer cancel()
		managerCtx := database.TxManagerIntoContext(raceCtx, tm)
		var catalogRequest, templateRequest concurrentRequest
		vmID, err := database.WithNewTx(managerCtx, func(gateCtx context.Context) (string, error) {
			gateTx, err := database.TxFromContext(gateCtx)
			if err != nil {
				return "", err
			}
			var gatePID int
			if err := gateTx.QueryRow(gateCtx, "select pg_backend_pid()").Scan(&gatePID); err != nil {
				return "", err
			}
			if _, err := gateTx.Exec(gateCtx, "select id from subnets where id=$1 for update", fixture.network.subnetID); err != nil {
				return "", err
			}
			catalogRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
				_, err := computeCatalog.Create(requestCtx, privatev1.ComputeInstanceCatalogItemsCreateRequest_builder{
					Object: privatev1.ComputeInstanceCatalogItem_builder{
						Metadata: privatev1.Metadata_builder{Name: "image-cycle-catalog", Tenant: testTenant}.Build(), Title: "Image cycle catalog",
						Template: privatev1.ComputeInstanceTemplateReference_builder{Id: "image-cycle-template"}.Build(),
						Fields: privatev1.ComputeInstanceCatalogItemFields_builder{
							DiskImage: privatev1.DiskImageReferenceFieldPolicy_builder{Locked: privatev1.DiskImageReference_builder{Id: otherImage, Tenant: auth.SharedTenant}.Build()}.Build(),
							NetworkAttachments: privatev1.ComputeNetworkAttachmentListFieldPolicy_builder{Locked: privatev1.ComputeNetworkAttachmentList_builder{Items: []*privatev1.ComputeNetworkAttachment{
								privatev1.ComputeNetworkAttachment_builder{Subnet: privatev1.SubnetLocalReference_builder{Id: fixture.network.subnetID}.Build()}.Build(),
							}}.Build()}.Build(),
						}.Build(),
					}.Build(),
				}.Build())
				return "", err
			})
			catalogPID := receiveConcurrentPID(raceCtx, catalogRequest)
			waitForPostgresBlocker(raceCtx, catalogPID, gatePID, "%subnets%for update%")
			ready, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			templateRequest = startConcurrentRequest(raceCtx, func(requestCtx context.Context) (string, error) {
				_, err := baremetalTemplates.Update(requestCtx, privatev1.BareMetalInstanceTemplatesUpdateRequest_builder{
					Object:     privatev1.BareMetalInstanceTemplate_builder{Id: baremetalTemplate, InstanceType: bareMetalInstanceTypeReference("race-baremetal-new")}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"instance_type"}},
				}.Build())
				if err != nil {
					return "", err
				}
				close(ready)
				select {
				case <-release:
					return "", nil
				case <-requestCtx.Done():
					return "", requestCtx.Err()
				}
			})
			templatePID := receiveConcurrentPID(raceCtx, templateRequest)
			Eventually(func() (bool, error) {
				select {
				case <-ready:
					return true, nil
				case result := <-templateRequest.result:
					return false, StopTrying("template request failed before lock barrier").Wrap(result.err)
				default:
				}
				var waiting bool
				err := testPool.QueryRow(raceCtx, "select $2 = any(pg_blocking_pids($1))", templatePID, catalogPID).Scan(&waiting)
				return waiting, err
			}, 10*time.Second, 10*time.Millisecond).Should(BeTrue())
			expectDiskImageSharedLock(raceCtx)
			vmCtx, cancelVM := context.WithCancel(gateCtx)
			defer cancelVM()
			vmResult := make(chan concurrentResult, 1)
			vmDone := make(chan struct{})
			go func() {
				defer close(vmDone)
				id, err := fixture.createVM(vmCtx, "image-cycle-vm", false)
				vmResult <- concurrentResult{id: id, err: err}
			}()
			stopVM := func() {
				cancelVM()
				<-vmDone
			}
			select {
			case result := <-vmResult:
				<-vmDone
				return result.id, result.err
			case result := <-catalogRequest.result:
				stopVM()
				if result.err == nil {
					return "", errors.New("catalog request finished while subnet remained held")
				}
				return "", fmt.Errorf("catalog request ended while subnet was held: %w", result.err)
			case result := <-templateRequest.result:
				stopVM()
				if result.err == nil {
					return "", errors.New("template request finished before release")
				}
				return "", fmt.Errorf("template request ended before release: %w", result.err)
			case <-raceCtx.Done():
				stopVM()
				return "", raceCtx.Err()
			}
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(vmID).NotTo(BeEmpty())
		Expect(receiveConcurrentResult(raceCtx, templateRequest).err).NotTo(HaveOccurred())
		Expect(receiveConcurrentResult(raceCtx, catalogRequest).err).NotTo(HaveOccurred())
	})
})
