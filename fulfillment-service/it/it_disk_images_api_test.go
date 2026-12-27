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
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

const diskImageAPISourceRef = "quay.io/containerdisks/fedora:41"

func createPublicDiskImageFixture(ctx context.Context, client publicv1.DiskImagesClient, tenant string, architectures ...publicv1.Architecture) *publicv1.DiskImage {
	GinkgoHelper()
	response, err := client.Create(ctx, publicv1.DiskImagesCreateRequest_builder{
		Object: publicDiskImageFixtureObject(resourceFixtureName(), tenant, architectures...),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	image := response.GetObject()
	Expect(image.GetId()).NotTo(BeEmpty())
	deferPublicDiskImageDeletion(client, image.GetId())
	return image
}

func publicDiskImageFixtureObject(name, tenant string, architectures ...publicv1.Architecture) *publicv1.DiskImage {
	if len(architectures) == 0 {
		architectures = []publicv1.Architecture{publicv1.Architecture_ARCHITECTURE_AMD64}
	}
	return publicv1.DiskImage_builder{
		Metadata: publicv1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
		Spec: publicv1.DiskImageSpec_builder{
			SourceType:    publicv1.SourceType_SOURCE_TYPE_REGISTRY,
			SourceRef:     diskImageAPISourceRef,
			GuestOsFamily: publicv1.GuestOSFamily_GUEST_OS_FAMILY_LINUX,
			Architecture:  architectures,
		}.Build(),
	}.Build()
}

func deferPublicDiskImageDeletion(client publicv1.DiskImagesClient, id string) {
	GinkgoHelper()
	DeferCleanup(func(ctx context.Context) {
		_, err := client.Delete(ctx, publicv1.DiskImagesDeleteRequest_builder{Id: id}.Build())
		Expect(err == nil || status.Code(err) == codes.NotFound).To(BeTrue(), "DiskImage cleanup failed: %v", err)
	})
}

var _ = Describe("DiskImage API", Label("disk-images", "area:vmaas"), func() {
	DescribeTable("public CRUD", func(ctx context.Context, persona string) {
		client := publicv1.NewDiskImagesClient(tool.ExternalView().UserConn())
		tenant := usersGroup
		requestedTenant := ""
		switch persona {
		case "provider admin":
			client = publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
			tenant = "shared"
			requestedTenant = tenant
		case "tenant admin":
			name, conn := createCatalogItemTenantAdminFixture(ctx)
			tenant = name
			client = publicv1.NewDiskImagesClient(conn)
		}
		image := createPublicDiskImageFixture(ctx, client, requestedTenant)
		got, err := client.Get(ctx, publicv1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(got.GetObject().GetMetadata().GetTenant()).To(Equal(tenant))
		spec := got.GetObject().GetSpec()
		Expect(spec.GetSourceRef()).To(Equal(diskImageAPISourceRef))
		Expect(spec.GetGuestOsFamily()).To(Equal(publicv1.GuestOSFamily_GUEST_OS_FAMILY_LINUX))
		Expect(spec.GetArchitecture()).To(ContainElement(publicv1.Architecture_ARCHITECTURE_AMD64))
		Expect(spec.GetLifecycle()).To(Equal(publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE))
		listed, err := client.List(ctx, publicv1.DiskImagesListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.name == %q", image.GetMetadata().GetName())),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(containsId(listed.GetItems(), image.GetId())).To(BeTrue())

		_, err = client.Delete(ctx, publicv1.DiskImagesDeleteRequest_builder{Id: image.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = client.Get(ctx, publicv1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
		expectCatalogItemStatusCode(err, codes.NotFound)
	},
		Entry("provider admin registers a shared image", "provider admin"),
		Entry("tenant admin registers an own-tenant image", "tenant admin"),
		Entry("tenant user registers an own-tenant image", "tenant user"),
	)

	It("round-trips an HTTP URL image and protects the digest through REST", func(ctx context.Context) {
		const path = "/api/fulfillment/v1/disk_images"
		const sourceRef = "https://images.example.com/fedora.qcow2"
		const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		client := tool.ExternalView().AdminClient()
		spec := map[string]any{
			"source_type":   "SOURCE_TYPE_HTTP_URL",
			"source_ref":    sourceRef,
			"sha256_digest": digest,
			"architecture":  []string{"ARCHITECTURE_AMD64"},
		}
		body := map[string]any{
			"metadata": map[string]string{"name": resourceFixtureName(), "tenant": "shared"},
			"spec":     spec,
		}
		code, created := quotaRESTRequest(ctx, client, http.MethodPost, path, body)
		Expect(code).To(Equal(http.StatusOK), "response: %v", created)
		Expect(created["id"]).To(BeAssignableToTypeOf(""))
		imagePath := path + "/" + created["id"].(string)
		DeferCleanup(func(ctx context.Context) {
			code, _ := quotaRESTRequest(ctx, client, http.MethodDelete, imagePath, nil)
			Expect(code).To(Equal(http.StatusOK))
		})
		Expect(created["spec"]).To(HaveKeyWithValue("sha256_digest", digest))

		code, rejected := quotaRESTRequest(ctx, client, http.MethodPatch, imagePath, map[string]any{
			"spec": map[string]string{"sha256_digest": ""},
		})
		Expect(code).To(Equal(http.StatusBadRequest), "response: %v", rejected)
		Expect(rejected["message"]).To(ContainSubstring("sha256_digest"))

		code, stored := quotaRESTRequest(ctx, client, http.MethodGet, imagePath, nil)
		Expect(code).To(Equal(http.StatusOK), "response: %v", stored)
		Expect(stored["spec"]).To(HaveKeyWithValue("source_type", "SOURCE_TYPE_HTTP_URL"))
		Expect(stored["spec"]).To(HaveKeyWithValue("source_ref", sourceRef))
		Expect(stored["spec"]).To(HaveKeyWithValue("sha256_digest", digest))

		delete(spec, "sha256_digest")
		body["metadata"] = map[string]string{"name": resourceFixtureName(), "tenant": "shared"}
		code, rejected = quotaRESTRequest(ctx, client, http.MethodPost, path, body)
		Expect(code).To(Equal(http.StatusBadRequest), "response: %v", rejected)
		Expect(rejected["message"]).To(ContainSubstring("sha256_digest"))

		spec["sha256_digest"] = digest[:63] + "g"
		code, rejected = quotaRESTRequest(ctx, client, http.MethodPost, path, body)
		Expect(code).To(Equal(http.StatusBadRequest), "response: %v", rejected)
		Expect(rejected["message"]).To(ContainSubstring("sha256_digest"))
	})

	It("registers and describes an HTTP URL image with the CLI", func(ctx context.Context) {
		const sourceRef = "https://images.example.com/fedora.qcow2"
		const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		home := GinkgoT().TempDir()
		_, stderr, exitCode := tool.LoginCLI(ctx, home, adminUsername, adminsPassword)
		Expect(exitCode).To(Equal(0), stderr)

		name := resourceFixtureName()
		_, stderr, exitCode = tool.RunCLI(ctx, home, "create", "diskimage", "--name", name,
			"--source-type", "http-url", "--source-ref", sourceRef, "--sha256-digest", digest, "--architecture", "amd64")
		Expect(exitCode).To(Equal(0), stderr)

		client := publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
		filter := fmt.Sprintf("this.metadata.name == %q", name)
		listed, err := client.List(ctx, publicv1.DiskImagesListRequest_builder{Filter: new(filter)}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1))
		image := listed.GetItems()[0]
		DeferCleanup(func(ctx context.Context) {
			_, err := client.Delete(ctx, publicv1.DiskImagesDeleteRequest_builder{Id: image.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
		})
		Expect(image.GetSpec().GetSourceType()).To(Equal(publicv1.SourceType_SOURCE_TYPE_HTTP_URL))
		Expect(image.GetSpec().GetSha256Digest()).To(Equal(digest))

		stdout, stderr, exitCode := tool.RunCLI(ctx, home, "describe", "diskimage", name)
		Expect(exitCode).To(Equal(0), stderr)
		Expect(stdout).To(ContainSubstring(sourceRef))
		Expect(stdout).To(MatchRegexp("(?m)^SHA-256 Digest: +" + digest + "$"))

		stdout, stderr, exitCode = tool.RunCLI(ctx, home, "create", "diskimage", "--name", resourceFixtureName(),
			"--source-type", "http-url", "--source-ref", sourceRef, "--sha256-digest", "short", "--architecture", "amd64")
		Expect(exitCode).NotTo(Equal(0))
		Expect(stdout + stderr).To(ContainSubstring("sha256_digest"))
	})

	Describe("Boot volume minimum", func() {
		const (
			minimumField = "minimum_boot_volume_size_gib"
			minimumPath  = "spec." + minimumField
		)
		var client publicv1.DiskImagesClient

		BeforeEach(func() {
			client = publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
		})

		create := func(ctx context.Context, name string, minimum *int32) (*publicv1.DiskImage, error) {
			GinkgoHelper()
			image := publicDiskImageFixtureObject(name, "shared")
			if minimum != nil {
				image.GetSpec().SetMinimumBootVolumeSizeGib(*minimum)
			}
			response, err := client.Create(ctx, publicv1.DiskImagesCreateRequest_builder{Object: image}.Build())
			if err != nil {
				return nil, err
			}
			created := response.GetObject()
			Expect(created.GetId()).NotTo(BeEmpty())
			deferPublicDiskImageDeletion(client, created.GetId())
			return created, nil
		}

		get := func(ctx context.Context, id string) *publicv1.DiskImage {
			GinkgoHelper()
			response, err := client.Get(ctx, publicv1.DiskImagesGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			return response.GetObject()
		}

		listByName := func(ctx context.Context, name string) []*publicv1.DiskImage {
			GinkgoHelper()
			response, err := client.List(ctx, publicv1.DiskImagesListRequest_builder{
				Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			return response.GetItems()
		}

		expectMinimum := func(image *publicv1.DiskImage, minimum *int32) {
			GinkgoHelper()
			Expect(image.GetSpec().HasMinimumBootVolumeSizeGib()).To(Equal(minimum != nil))
			if minimum != nil {
				Expect(image.GetSpec().GetMinimumBootVolumeSizeGib()).To(Equal(*minimum))
			}
		}

		loginCLI := func(ctx context.Context) string {
			GinkgoHelper()
			home, err := tool.NewCLIHomeDir()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(os.RemoveAll, home)
			_, _, code := tool.LoginCLI(ctx, home, adminUsername, adminsPassword)
			Expect(code).To(Equal(0), "public CLI login failed")
			return home
		}

		DescribeTable("registers a positive or absent minimum through gRPC",
			func(ctx context.Context, minimum *int32, expected codes.Code) {
				name := resourceFixtureName()
				image, err := create(ctx, name, minimum)
				Expect(status.Code(err)).To(Equal(expected))
				if expected == codes.InvalidArgument {
					Expect(status.Convert(err).Message()).To(ContainSubstring(minimumField))
					Expect(listByName(ctx, name)).To(BeEmpty())
					return
				}
				expectMinimum(get(ctx, image.GetId()), minimum)
			},
			Entry("omits the minimum", nil, codes.OK),
			Entry("returns the registered minimum", new(int32(30)), codes.OK),
			Entry("rejects explicit zero", new(int32(0)), codes.InvalidArgument),
			Entry("rejects a negative minimum", new(int32(-1)), codes.InvalidArgument),
		)

		DescribeTable("rejects malformed minimums through REST", func(ctx context.Context, value string) {
			name := resourceFixtureName()
			data := fmt.Sprintf(`{
				"metadata": {"name": %q, "tenant": "shared"},
				"spec": {
					"source_type": "SOURCE_TYPE_REGISTRY",
					"source_ref": %q,
					"guest_os_family": "GUEST_OS_FAMILY_LINUX",
					"architecture": ["ARCHITECTURE_AMD64"],
					"minimum_boot_volume_size_gib": %s
				}
			}`, name, diskImageAPISourceRef, value)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, "/api/fulfillment/v1/disk_images", strings.NewReader(data))
			Expect(err).NotTo(HaveOccurred())
			request.Header.Set("Content-Type", "application/json")
			response, err := tool.ExternalView().AdminClient().Do(request)
			Expect(err).NotTo(HaveOccurred())
			defer response.Body.Close()
			Expect(response.StatusCode).To(Equal(http.StatusBadRequest))
			var body struct {
				Message string `json:"message"`
			}
			Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
			Expect(body.Message).To(ContainSubstring("minimumBootVolumeSizeGib"))
			Expect(listByName(ctx, name)).To(BeEmpty())
		},
			Entry("rejects a fractional minimum", "30.5"),
			Entry("rejects an out-of-range minimum", "2147483648"),
		)

		DescribeTable("preserves the minimum on public updates",
			func(ctx context.Context, initial, updated *int32, path string, expected codes.Code) {
				image, err := create(ctx, resourceFixtureName(), initial)
				Expect(err).NotTo(HaveOccurred())
				before := get(ctx, image.GetId())
				update := publicv1.DiskImage_builder{Id: image.GetId()}
				if updated != nil {
					update.Spec = publicv1.DiskImageSpec_builder{MinimumBootVolumeSizeGib: updated}.Build()
				}
				if path == "metadata.labels" {
					update.Metadata = publicv1.Metadata_builder{Labels: map[string]string{"purpose": "test"}}.Build()
				}
				_, err = client.Update(ctx, publicv1.DiskImagesUpdateRequest_builder{
					Object:     update.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{path}},
				}.Build())
				Expect(status.Code(err)).To(Equal(expected))
				stored := get(ctx, image.GetId())
				expectMinimum(stored, initial)
				if expected == codes.InvalidArgument {
					Expect(status.Convert(err).Message()).To(ContainSubstring(minimumField))
					Expect(proto.Equal(stored, before)).To(BeTrue())
				} else {
					Expect(stored.GetMetadata().GetLabels()).To(HaveKeyWithValue("purpose", "test"))
				}
			},
			Entry("rejects a changed value", new(int32(30)), new(int32(40)), minimumPath, codes.InvalidArgument),
			Entry("rejects an explicit clear", new(int32(30)), nil, minimumPath, codes.InvalidArgument),
			Entry("rejects adding a minimum", nil, new(int32(30)), minimumPath, codes.InvalidArgument),
			Entry("keeps the value after a label update", new(int32(30)), nil, "metadata.labels", codes.OK),
			Entry("keeps absence after a label update", nil, nil, "metadata.labels", codes.OK),
		)

		It("registers the minimum from a public CLI manifest", func(ctx context.Context) {
			home := loginCLI(ctx)

			name := resourceFixtureName()
			manifest := fmt.Sprintf(`'@type': type.googleapis.com/osac.public.v1.DiskImage
metadata:
  name: %s
  tenant: shared
spec:
  source_type: SOURCE_TYPE_REGISTRY
  source_ref: %s
  guest_os_family: GUEST_OS_FAMILY_LINUX
  architecture:
    - ARCHITECTURE_AMD64
  minimum_boot_volume_size_gib: 30
`, name, diskImageAPISourceRef)
			path := filepath.Join(home, "disk-image.yaml")
			Expect(os.WriteFile(path, []byte(manifest), 0o600)).To(Succeed())
			_, stderr, code := tool.RunCLI(ctx, home, "create", "-f", path)
			Expect(code).To(Equal(0), "CLI registration: %s", stderr)
			images := listByName(ctx, name)
			Expect(images).To(HaveLen(1))
			id := images[0].GetId()
			deferPublicDiskImageDeletion(client, id)
			expectMinimum(get(ctx, id), new(int32(30)))
		})

		DescribeTable("round trips the minimum through the direct diskimage commands",
			func(ctx context.Context, flags []string, minimum *int32, tableValue, description string) {
				home := loginCLI(ctx)
				name := resourceFixtureName()
				args := append([]string{"--tenant", "shared", "create", "diskimage", "--name", name,
					"--source-ref", diskImageAPISourceRef, "--architecture", "amd64"}, flags...)
				_, stderr, code := tool.RunCLI(ctx, home, args...)
				Expect(code).To(Equal(0), "CLI registration: %s", stderr)
				images := listByName(ctx, name)
				Expect(images).To(HaveLen(1))
				id := images[0].GetId()
				deferPublicDiskImageDeletion(client, id)
				expectMinimum(get(ctx, id), minimum)

				stdout, stderr, code := tool.RunCLI(ctx, home, "--tenant", "shared", "get", "diskimage", name)
				Expect(code).To(Equal(0), "CLI get: %s", stderr)
				Expect(stdout).To(MatchRegexp(`(?m)^NAME.*\bMINIMUM_BOOT_VOLUME_SIZE_GIB[ \t]+TENANT[ \t]*$`))
				Expect(stdout).To(MatchRegexp(`(?m)^` + regexp.QuoteMeta(name) + `\b.*[ \t]+` + tableValue + `[ \t]+shared[ \t]*$`))

				stdout, stderr, code = tool.RunCLI(ctx, home, "--tenant", "shared", "describe", "diskimage", name)
				Expect(code).To(Equal(0), "CLI describe: %s", stderr)
				Expect(stdout).To(MatchRegexp(`(?m)^Minimum Boot Volume Size:[ \t]+` + description + `[ \t]*$`))
			},
			Entry("shows a registered minimum", []string{"--minimum-boot-volume-size-gib", "30"}, new(int32(30)), "30", "30 GiB"),
			Entry("shows an unset minimum", nil, nil, "-", "unset"),
		)

		It("rejects an explicitly supplied zero through the direct create command", func(ctx context.Context) {
			home := loginCLI(ctx)
			name := resourceFixtureName()
			_, stderr, code := tool.RunCLI(ctx, home, "--tenant", "shared", "create", "diskimage", "--name", name,
				"--source-ref", diskImageAPISourceRef, "--architecture", "amd64", "--minimum-boot-volume-size-gib", "0")
			Expect(code).NotTo(Equal(0))
			Expect(stderr).To(ContainSubstring(minimumField))
			Expect(listByName(ctx, name)).To(BeEmpty())
		})
	})

	It("filters disk images by architecture", func(ctx context.Context) {
		client := publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
		image := createPublicDiskImageFixture(ctx, client, "shared")
		filter := fmt.Sprintf("this.id == %q && 1 in this.spec.architecture", image.GetId())
		listed, err := client.List(ctx, publicv1.DiskImagesListRequest_builder{Filter: new(filter)}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(HaveLen(1))
		Expect(listed.GetItems()[0].GetId()).To(Equal(image.GetId()))

		filter = fmt.Sprintf("this.id == %q && 2 in this.spec.architecture", image.GetId())
		listed, err = client.List(ctx, publicv1.DiskImagesListRequest_builder{Filter: new(filter)}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(listed.GetItems()).To(BeEmpty())

		arm64 := createPublicDiskImageFixture(ctx, client, "shared", publicv1.Architecture_ARCHITECTURE_ARM64)
		s390x := createPublicDiskImageFixture(ctx, client, "shared", publicv1.Architecture_ARCHITECTURE_S390X)
		filter = fmt.Sprintf("this.id in [%q, %q, %q] && (2 in this.spec.architecture || 3 in this.spec.architecture)",
			image.GetId(), arm64.GetId(), s390x.GetId())
		listed, err = client.List(ctx, publicv1.DiskImagesListRequest_builder{Filter: new(filter)}.Build())
		Expect(err).NotTo(HaveOccurred())
		ids := make([]string, len(listed.GetItems()))
		for i, item := range listed.GetItems() {
			ids[i] = item.GetId()
		}
		Expect(ids).To(ConsistOf(arm64.GetId(), s390x.GetId()))
	})

	It("deprecates, hides obsolete images, filters explicitly, and reactivates", func(ctx context.Context) {
		client := publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
		available := createPublicDiskImageFixture(ctx, client, "shared")
		image := createPublicDiskImageFixture(ctx, client, "shared")
		filter := fmt.Sprintf("this.metadata.name in [%q, %q]", available.GetMetadata().GetName(), image.GetMetadata().GetName())
		setLifecycle := func(lifecycle publicv1.DiskImageLifecycle) *publicv1.DiskImage {
			GinkgoHelper()
			_, err := client.Update(ctx, publicv1.DiskImagesUpdateRequest_builder{
				Object: publicv1.DiskImage_builder{
					Id: image.GetId(), Spec: publicv1.DiskImageSpec_builder{Lifecycle: lifecycle}.Build(),
				}.Build(),
				UpdateMask: catalogItemUpdateMask("spec.lifecycle"),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			got, err := client.Get(ctx, publicv1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetLifecycle()).To(Equal(lifecycle))
			return got.GetObject()
		}
		listImages := func(expression string) []*publicv1.DiskImage {
			GinkgoHelper()
			listed, err := client.List(ctx, publicv1.DiskImagesListRequest_builder{Filter: new(expression)}.Build())
			Expect(err).NotTo(HaveOccurred())
			return listed.GetItems()
		}

		deprecated := setLifecycle(publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_DEPRECATED)
		Expect(deprecated.GetSpec().GetDeprecation().GetDeprecationTimestamp()).NotTo(BeNil())
		Expect(containsId(listImages(filter), image.GetId())).To(BeTrue())

		obsolete := setLifecycle(publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE)
		Expect(obsolete.GetSpec().GetDeprecation().GetObsolescenceTimestamp()).NotTo(BeNil())
		visible := listImages(filter)
		Expect(containsId(visible, available.GetId())).To(BeTrue())
		Expect(containsId(visible, image.GetId())).To(BeFalse())
		Expect(containsId(listImages(filter+" && this.spec.lifecycle == 3"), image.GetId())).To(BeTrue())

		reactivated := setLifecycle(publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_AVAILABLE)
		Expect(reactivated.GetSpec().GetDeprecation().GetDeprecationTimestamp()).To(BeNil())
		Expect(reactivated.GetSpec().GetDeprecation().GetObsolescenceTimestamp()).To(BeNil())
		Expect(containsId(listImages(filter), image.GetId())).To(BeTrue())
	})

	It("resolves template image defaults by name and protects the image until the template is deleted", func(ctx context.Context) {
		client := publicv1.NewDiskImagesClient(tool.ExternalView().AdminConn())
		image := createPublicDiskImageFixture(ctx, client, "shared")
		templateID := createComputeInstanceTemplateFixture(ctx, privatev1.ComputeInstanceTemplateSpecDefaults_builder{
			DiskImage: privatev1.DiskImageReference_builder{Name: image.GetMetadata().GetName(), Tenant: "shared"}.Build(),
		}.Build(), nil)
		templates := privatev1.NewComputeInstanceTemplatesClient(tool.InternalView().AdminConn())
		got, err := templates.Get(ctx, privatev1.ComputeInstanceTemplatesGetRequest_builder{Id: templateID}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(got.GetObject().GetSpecDefaults().GetDiskImage().GetId()).To(Equal(image.GetId()))

		_, err = client.Delete(ctx, publicv1.DiskImagesDeleteRequest_builder{Id: image.GetId()}.Build())
		expectCatalogItemStatusCode(err, codes.FailedPrecondition)
		Expect(status.Convert(err).Message()).To(ContainSubstring("compute instance template"))
		_, err = templates.Delete(ctx, privatev1.ComputeInstanceTemplatesDeleteRequest_builder{Id: templateID}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = client.Delete(ctx, publicv1.DiskImagesDeleteRequest_builder{Id: image.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = client.Get(ctx, publicv1.DiskImagesGetRequest_builder{Id: image.GetId()}.Build())
		expectCatalogItemStatusCode(err, codes.NotFound)
	})
})
