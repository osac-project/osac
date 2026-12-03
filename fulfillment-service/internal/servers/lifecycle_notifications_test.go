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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("lifecycle notification mapping", func() {
	DescribeTable("compute instance states",
		func(state privatev1.ComputeInstanceState, severity, label string, ok bool) {
			gotSeverity, gotLabel, gotOK := computeInstanceLifecycleEvent(state)
			Expect(gotOK).To(Equal(ok))
			Expect(gotSeverity).To(Equal(severity))
			Expect(gotLabel).To(Equal(label))
		},
		Entry("starting → provisioning",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STARTING,
			notificationSeverityInfo, lifecycleLabelProvisioning, true),
		Entry("running → ready",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
			notificationSeverityInfo, lifecycleLabelReady, true),
		Entry("failed → failed",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_FAILED,
			notificationSeverityCritical, lifecycleLabelFailed, true),
		Entry("stopping is ignored",
			privatev1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_STOPPING,
			"", "", false),
	)

	DescribeTable("cluster states",
		func(state privatev1.ClusterState, severity, label string, ok bool) {
			gotSeverity, gotLabel, gotOK := clusterLifecycleEvent(state)
			Expect(gotOK).To(Equal(ok))
			Expect(gotSeverity).To(Equal(severity))
			Expect(gotLabel).To(Equal(label))
		},
		Entry("progressing → provisioning",
			privatev1.ClusterState_CLUSTER_STATE_PROGRESSING,
			notificationSeverityInfo, lifecycleLabelProvisioning, true),
		Entry("ready → ready",
			privatev1.ClusterState_CLUSTER_STATE_READY,
			notificationSeverityInfo, lifecycleLabelReady, true),
		Entry("failed → failed",
			privatev1.ClusterState_CLUSTER_STATE_FAILED,
			notificationSeverityCritical, lifecycleLabelFailed, true),
		Entry("deleting is ignored",
			privatev1.ClusterState_CLUSTER_STATE_DELETING,
			"", "", false),
	)

	DescribeTable("bare metal instance states",
		func(state privatev1.BareMetalInstanceState, severity, label string, ok bool) {
			gotSeverity, gotLabel, gotOK := bareMetalInstanceLifecycleEvent(state)
			Expect(gotOK).To(Equal(ok))
			Expect(gotSeverity).To(Equal(severity))
			Expect(gotLabel).To(Equal(label))
		},
		Entry("provisioning → provisioning",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_PROVISIONING,
			notificationSeverityInfo, lifecycleLabelProvisioning, true),
		Entry("starting → provisioning",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STARTING,
			notificationSeverityInfo, lifecycleLabelProvisioning, true),
		Entry("running → ready",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_RUNNING,
			notificationSeverityInfo, lifecycleLabelReady, true),
		Entry("failed → failed",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_FAILED,
			notificationSeverityCritical, lifecycleLabelFailed, true),
		Entry("stopping is ignored",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPING,
			"", "", false),
		Entry("stopped is ignored",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_STOPPED,
			"", "", false),
		Entry("deleting is ignored",
			privatev1.BareMetalInstanceState_BARE_METAL_INSTANCE_STATE_DELETING,
			"", "", false),
	)
})
