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
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const controllerSubjectUser = "service-account-osac-controller"

func caasWorkerMetadataContext(controller bool) context.Context {
	user := "tenant-user"
	if controller {
		user = controllerSubjectUser
	}
	return auth.ContextWithSubject(context.Background(), &auth.Subject{User: user})
}

func caasWorkerMetadataInstance(annotations, labels map[string]string) *privatev1.BareMetalInstance {
	return privatev1.BareMetalInstance_builder{
		Metadata: privatev1.Metadata_builder{
			Name:        "worker-0",
			Tenant:      "tenant",
			Annotations: annotations,
			Labels:      labels,
		}.Build(),
	}.Build()
}

var _ = Describe("CaaS worker ownership metadata on create", func() {
	It("allows a controller-created worker", func() {
		candidate := caasWorkerMetadataInstance(
			map[string]string{clusterAPIIDAnnotation: "cluster-id"}, nil)

		Expect(guardCaaSWorkerMetadata(caasWorkerMetadataContext(true), candidate)).To(Succeed())
	})

	It("leaves ordinary instances without ownership metadata untouched", func() {
		candidate := caasWorkerMetadataInstance(nil, nil)

		Expect(guardCaaSWorkerMetadata(caasWorkerMetadataContext(false), candidate)).To(Succeed())
	})

	DescribeTable("rejects tenant-supplied ownership metadata",
		func(entry *privatev1.BareMetalInstance) {
			err := guardCaaSWorkerMetadata(caasWorkerMetadataContext(false), entry)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		},
		Entry("cluster identity", caasWorkerMetadataInstance(
			map[string]string{clusterAPIIDAnnotation: "cluster-id"}, nil)),
	)
})

var _ = Describe("CaaS worker ownership metadata on update", func() {
	leasedWorker := func() *privatev1.BareMetalInstance {
		return caasWorkerMetadataInstance(
			map[string]string{clusterAPIIDAnnotation: "cluster-id"}, nil)
	}

	It("lets the controller change the metadata", func() {
		candidate := caasWorkerMetadataInstance(
			map[string]string{clusterAPIIDAnnotation: "other-cluster"}, nil)

		Expect(rejectCaaSWorkerMetadataTamper(caasWorkerMetadataContext(true), leasedWorker(), candidate)).To(Succeed())
	})

	It("lets a tenant update unrelated fields", func() {
		Expect(rejectCaaSWorkerMetadataTamper(
			caasWorkerMetadataContext(false), leasedWorker(), leasedWorker())).To(Succeed())
	})

	DescribeTable("rejects tenant changes to ownership metadata",
		func(current, candidate *privatev1.BareMetalInstance) {
			err := rejectCaaSWorkerMetadataTamper(caasWorkerMetadataContext(false), current, candidate)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
		},
		Entry("cluster identity", leasedWorker(), caasWorkerMetadataInstance(
			map[string]string{clusterAPIIDAnnotation: "other-cluster"}, nil)),
	)
})
