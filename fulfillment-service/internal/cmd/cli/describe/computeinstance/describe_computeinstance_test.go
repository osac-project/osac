/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package computeinstance

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/help"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func formatComputeInstance(ci *publicv1.ComputeInstance) string {
	var buf bytes.Buffer
	GinkgoHelper()
	Expect(renderComputeInstance(&buf, ci, nil)).To(Succeed())
	return buf.String()
}

var _ = Describe("Describe Compute Instance", func() {
	DescribeTable("returns output errors",
		func(id string) {
			outputErr := fmt.Errorf("output unavailable")
			reader, writer := io.Pipe()
			Expect(reader.CloseWithError(outputErr)).To(Succeed())
			DeferCleanup(writer.Close)

			Expect(renderComputeInstance(writer, &publicv1.ComputeInstance{Id: id}, nil)).To(MatchError(outputErr))
		},
		Entry("when the final flush fails", "ci-001"),
		Entry("when a formfeed flushes during a write", "ci-001\f"),
	)

	It("should display all fields when set", func() {
		ci := &publicv1.ComputeInstance{
			Id: "ci-001",
			Spec: &publicv1.ComputeInstanceSpec{
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "tpl-small-001"}.Build(),
			},
			Status: &publicv1.ComputeInstanceStatus{
				State: publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
			},
		}
		output := formatComputeInstance(ci)
		Expect(output).To(ContainSubstring("ci-001"))
		Expect(output).To(MatchRegexp(`Catalog Item:\s+-`))
		Expect(output).NotTo(ContainSubstring("Template:"))
		Expect(output).To(ContainSubstring("RUNNING"))
	})

	It("should strip COMPUTE_INSTANCE_STATE_ prefix from state", func() {
		ci := &publicv1.ComputeInstance{
			Id: "ci-002",
			Status: &publicv1.ComputeInstanceStatus{
				State: publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
			},
		}
		output := formatComputeInstance(ci)
		Expect(output).To(ContainSubstring("RUNNING"))
		Expect(output).NotTo(ContainSubstring("COMPUTE_INSTANCE_STATE_"))
	})

	It("should show '-' for catalog item when spec is nil", func() {
		ci := &publicv1.ComputeInstance{
			Id: "ci-003",
		}
		output := formatComputeInstance(ci)
		Expect(output).To(MatchRegexp(`Catalog Item:\s+-`))
	})

	It("should display last_restarted_at when set", func() {
		restartTime := time.Date(2026, 3, 15, 10, 30, 0, 0, time.UTC)
		ci := &publicv1.ComputeInstance{
			Id: "ci-test-001",
			Spec: &publicv1.ComputeInstanceSpec{
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "tpl-small-001"}.Build(),
			},
			Status: &publicv1.ComputeInstanceStatus{
				State:           publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
				LastRestartedAt: timestamppb.New(restartTime),
			},
		}

		output := formatComputeInstance(ci)
		Expect(output).NotTo(ContainSubstring("Template:"))
		Expect(output).To(ContainSubstring("Catalog Item:"))
		Expect(output).To(ContainSubstring("Last Restarted At:"))
		Expect(output).To(ContainSubstring("2026-03-15T10:30:00Z"))
	})

	It("should omit last_restarted_at when not set", func() {
		ci := &publicv1.ComputeInstance{
			Id: "ci-test-002",
			Spec: &publicv1.ComputeInstanceSpec{
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "tpl-small-001"}.Build(),
			},
			Status: &publicv1.ComputeInstanceStatus{
				State: publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
			},
		}

		output := formatComputeInstance(ci)
		Expect(output).NotTo(ContainSubstring("Template:"))
		Expect(output).To(ContainSubstring("Catalog Item:"))
		Expect(output).NotTo(ContainSubstring("Last Restarted At:"))
	})

	It("should omit last_restarted_at when status is nil", func() {
		ci := &publicv1.ComputeInstance{
			Id: "ci-test-003",
			Spec: &publicv1.ComputeInstanceSpec{
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "tpl-small-001"}.Build(),
			},
		}

		output := formatComputeInstance(ci)
		Expect(output).NotTo(ContainSubstring("Template:"))
		Expect(output).To(ContainSubstring("Catalog Item:"))
		Expect(output).To(MatchRegexp(`State:\s+-`))
		Expect(output).NotTo(ContainSubstring("Last Restarted At:"))
	})

	It("should NOT show Template: row even when template is set on spec", func() {
		ci := &publicv1.ComputeInstance{
			Id: "ci-010",
			Spec: &publicv1.ComputeInstanceSpec{
				Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "tpl-small-001"}.Build(),
			},
		}
		output := formatComputeInstance(ci)
		Expect(output).NotTo(ContainSubstring("Template:"))
		Expect(output).To(ContainSubstring("Catalog Item:"))
	})

	It("should show catalog item ID when set", func() {
		ci := &publicv1.ComputeInstance{
			Spec: publicv1.ComputeInstanceSpec_builder{
				CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: "my-ci-catalog-item"}.Build(),
			}.Build(),
		}
		output := formatComputeInstance(ci)
		Expect(output).To(MatchRegexp(`Catalog Item:\s+my-ci-catalog-item`))
	})
})

var _ = Describe("Compute instance identity and network fields", func() {
	It("should display name, instance type, disk image, and IPs when set", func() {
		ci := &publicv1.ComputeInstance{
			Id:       "ci-identity-001",
			Metadata: publicv1.Metadata_builder{Name: "my-vm"}.Build(),
			Spec: publicv1.ComputeInstanceSpec_builder{
				CatalogItem:  publicv1.ComputeInstanceCatalogItemReference_builder{Name: "small"}.Build(),
				InstanceType: publicv1.InstanceTypeReference_builder{Name: "cx2.2xlarge"}.Build(),
				DiskImage:    publicv1.DiskImageReference_builder{Name: "rhel-9"}.Build(),
			}.Build(),
			Status: &publicv1.ComputeInstanceStatus{
				State:             publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
				ExternalIpAddress: "203.0.113.10",
				ComputeNetworkAttachmentStatuses: []*publicv1.ComputeNetworkAttachmentStatus{
					publicv1.ComputeNetworkAttachmentStatus_builder{IpAddress: "10.0.0.5"}.Build(),
				},
			},
		}

		output := formatComputeInstance(ci)
		Expect(output).To(MatchRegexp(`ID:\s+ci-identity-001`))
		Expect(output).To(MatchRegexp(`Name:\s+my-vm`))
		Expect(output).To(MatchRegexp(`Catalog Item:\s+small`))
		Expect(output).To(MatchRegexp(`Instance Type:\s+cx2\.2xlarge`))
		Expect(output).To(MatchRegexp(`Disk Image:\s+rhel-9`))
		Expect(output).To(MatchRegexp(`Internal IP:\s+10\.0\.0\.5\n`))
		Expect(output).To(MatchRegexp(`External IP:\s+203\.0\.113\.10`))
		Expect(output).To(MatchRegexp(`State:\s+RUNNING`))
	})

	It("should prefer reference names over ids for instance type and disk image", func() {
		ci := &publicv1.ComputeInstance{
			Spec: publicv1.ComputeInstanceSpec_builder{
				InstanceType: publicv1.InstanceTypeReference_builder{Id: "type-id", Name: "named-type"}.Build(),
				DiskImage:    publicv1.DiskImageReference_builder{Id: "image-id", Name: "named-image"}.Build(),
			}.Build(),
		}

		output := formatComputeInstance(ci)
		Expect(output).To(MatchRegexp(`Instance Type:\s+named-type`))
		Expect(output).To(MatchRegexp(`Disk Image:\s+named-image`))
		Expect(output).NotTo(ContainSubstring("type-id"))
		Expect(output).NotTo(ContainSubstring("image-id"))
	})

	It("should fall back to reference ids when names are empty", func() {
		ci := &publicv1.ComputeInstance{
			Spec: publicv1.ComputeInstanceSpec_builder{
				InstanceType: publicv1.InstanceTypeReference_builder{Id: "type-id-only"}.Build(),
				DiskImage:    publicv1.DiskImageReference_builder{Id: "image-id-only"}.Build(),
			}.Build(),
		}

		output := formatComputeInstance(ci)
		Expect(output).To(MatchRegexp(`Instance Type:\s+type-id-only`))
		Expect(output).To(MatchRegexp(`Disk Image:\s+image-id-only`))
	})

	It("should show '-' for unset identity and network fields", func() {
		output := formatComputeInstance(&publicv1.ComputeInstance{Id: "ci-empty"})
		Expect(output).To(MatchRegexp(`Name:\s+-`))
		Expect(output).To(MatchRegexp(`Instance Type:\s+-`))
		Expect(output).To(MatchRegexp(`Disk Image:\s+-`))
		Expect(output).To(MatchRegexp(`Internal IP:\s+-`))
		Expect(output).To(MatchRegexp(`External IP:\s+-`))
	})

	It("should fall back to status.interfaces when there are no attachment statuses", func() {
		ci := &publicv1.ComputeInstance{
			Status: &publicv1.ComputeInstanceStatus{
				Interfaces: []*publicv1.ComputeInstanceInterfaceStatus{
					publicv1.ComputeInstanceInterfaceStatus_builder{IpAddress: "10.128.0.42"}.Build(),
					publicv1.ComputeInstanceInterfaceStatus_builder{MacAddress: "aa:bb:cc:dd:ee:ff"}.Build(),
				},
			},
		}

		output := formatComputeInstance(ci)
		Expect(output).To(MatchRegexp(`Internal IP:\s+10\.128\.0\.42`))
	})

	It("should show only the primary interface's IP, and '-' while it has none", func() {
		status := &publicv1.ComputeInstanceStatus{
			ComputeNetworkAttachmentStatuses: []*publicv1.ComputeNetworkAttachmentStatus{
				publicv1.ComputeNetworkAttachmentStatus_builder{IpAddress: "10.0.0.5"}.Build(),
				publicv1.ComputeNetworkAttachmentStatus_builder{IpAddress: "10.200.1.9"}.Build(),
			},
			Interfaces: []*publicv1.ComputeInstanceInterfaceStatus{
				publicv1.ComputeInstanceInterfaceStatus_builder{IpAddress: "10.200.1.9"}.Build(),
			},
		}
		Expect(formatComputeInstance(&publicv1.ComputeInstance{Status: status})).To(MatchRegexp(`Internal IP:\s+10\.0\.0\.5\n`))

		status.GetComputeNetworkAttachmentStatuses()[0].SetIpAddress("")
		Expect(formatComputeInstance(&publicv1.ComputeInstance{Status: status})).To(MatchRegexp(`Internal IP:\s+-\n`))
	})
})

type fakeComputeInstancesServer struct {
	publicv1.UnimplementedComputeInstancesServer
	item *publicv1.ComputeInstance
}

func (s *fakeComputeInstancesServer) List(context.Context,
	*publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
	return publicv1.ComputeInstancesListResponse_builder{
		Items: []*publicv1.ComputeInstance{s.item}, Size: 1, Total: 1,
	}.Build(), nil
}

type fakeSubnetsServer struct {
	publicv1.UnimplementedSubnetsServer
	filters []string
	items   []*publicv1.Subnet
	err     error
}

func (s *fakeSubnetsServer) List(_ context.Context,
	request *publicv1.SubnetsListRequest) (*publicv1.SubnetsListResponse, error) {
	s.filters = append(s.filters, request.GetFilter())
	if s.err != nil {
		return nil, s.err
	}
	size := int32(len(s.items))
	return publicv1.SubnetsListResponse_builder{Items: s.items, Size: size, Total: size}.Build(), nil
}

var _ = Describe("Compute instance interfaces", func() {
	attachment := func(id, name string) *publicv1.ComputeNetworkAttachment {
		return publicv1.ComputeNetworkAttachment_builder{
			Subnet: publicv1.SubnetLocalReference_builder{Id: id, Name: name}.Build(),
		}.Build()
	}
	subnet := func(id, network string, assignment publicv1.SubnetIpv4AddressAssignment) *publicv1.Subnet {
		return publicv1.Subnet_builder{Id: id, Spec: publicv1.SubnetSpec_builder{
			VirtualNetwork:        publicv1.VirtualNetworkLocalReference_builder{Id: network + "-id", Name: network}.Build(),
			Ipv4AddressAssignment: assignment,
		}.Build()}.Build()
	}
	const (
		dhcp   = publicv1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_DHCP
		static = publicv1.SubnetIpv4AddressAssignment_SUBNET_IPV4_ADDRESS_ASSIGNMENT_STATIC
	)
	var (
		ci      *publicv1.ComputeInstance
		subnets *fakeSubnetsServer
		stderr  bytes.Buffer
	)

	BeforeEach(func() {
		ci = publicv1.ComputeInstance_builder{
			Id: "vm-id",
			Spec: publicv1.ComputeInstanceSpec_builder{NetworkAttachments: []*publicv1.ComputeNetworkAttachment{
				attachment("sn-1", "web"), attachment("sn-2", "storage-a"), attachment("sn-3", "management"),
			}}.Build(),
			Status: publicv1.ComputeInstanceStatus_builder{
				ComputeNetworkAttachmentStatuses: []*publicv1.ComputeNetworkAttachmentStatus{
					publicv1.ComputeNetworkAttachmentStatus_builder{SubnetRef: "sn-1", IpAddress: "10.0.1.17"}.Build(),
					publicv1.ComputeNetworkAttachmentStatus_builder{SubnetRef: "sn-2", IpAddress: "10.200.1.9"}.Build(),
					publicv1.ComputeNetworkAttachmentStatus_builder{SubnetRef: "sn-3"}.Build(),
				},
			}.Build(),
		}.Build()
		stderr.Reset()
		// In another order than the attachments.
		subnets = &fakeSubnetsServer{items: []*publicv1.Subnet{
			subnet("sn-3", "oob", static), subnet("sn-2", "storage", dhcp), subnet("sn-1", "default", dhcp),
		}}
	})

	// describe runs the command and returns the interface table, without trailing spaces.
	describe := func() (string, error) {
		GinkgoHelper()
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		publicv1.RegisterComputeInstancesServer(server.Registrar(), &fakeComputeInstancesServer{item: ci})
		publicv1.RegisterSubnetsServer(server.Registrar(), subnets)
		server.Start()

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		settings, err := config.NewSettings().SetLogger(logger).SetDir(GinkgoT().TempDir()).Build()
		Expect(err).NotTo(HaveOccurred())
		settings.SetAddress(server.Address())
		settings.SetPlaintext(true)
		var stdout bytes.Buffer
		console, err := terminal.NewConsole().SetLogger(logger).SetStdout(&stdout).SetStderr(&stderr).Build()
		Expect(err).NotTo(HaveOccurred())
		ctx := config.SettingsIntoContext(logging.LoggerIntoContext(context.Background(), logger), settings)

		cmd := Cmd()
		cmd.SetContext(terminal.ConsoleIntoContext(ctx, console))
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{"vm-id"})
		err = cmd.Execute()
		_, table, _ := strings.Cut(stdout.String(), "\nInterfaces:\n")
		lines := strings.Split(table, "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " ")
		}
		return strings.Join(lines, "\n"), err
	}

	It("prints one row per interface in stored order", func() {
		table, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(table).To(Equal(strings.Join([]string{
			"  NAME    ROLE       VIRTUAL NETWORK  SUBNET      ADDRESS",
			"  tenant  primary    default          web         10.0.1.17",
			"  net1    secondary  storage          storage-a   10.200.1.9",
			"  net2    secondary  oob              management  set in guest",
			"",
		}, "\n")))
		Expect(subnets.filters).To(Equal([]string{`this.id in ["sn-1", "sn-2", "sn-3"]`}))
	})

	It("leaves an address empty until it is known", func() {
		ci.GetStatus().GetComputeNetworkAttachmentStatuses()[1].SetIpAddress("")
		table, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(table).To(ContainSubstring("  net1    secondary  storage          storage-a\n"))

		By("having no status at all yet")
		ci.ClearStatus()
		table, err = describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(table).To(ContainSubstring("  tenant  primary    default          web\n"))
		Expect(table).To(ContainSubstring("  net2    secondary  oob              management  set in guest\n"))
	})

	It("shows the address of the default pod network on the primary interface with provider networking disabled", func() {
		ci.GetSpec().SetNetworkAttachments(ci.GetSpec().GetNetworkAttachments()[:1])
		ci.SetStatus(publicv1.ComputeInstanceStatus_builder{Interfaces: []*publicv1.ComputeInstanceInterfaceStatus{
			publicv1.ComputeInstanceInterfaceStatus_builder{Name: "default", IpAddress: "10.128.0.42"}.Build(),
		}}.Build())
		table, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(table).To(ContainSubstring("  tenant  primary  default          web     10.128.0.42\n"))
	})

	It("prints what the instance says about a subnet that the caller can't see", func() {
		subnets.items = subnets.items[:2]
		table, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(table).To(ContainSubstring("  tenant  primary    -                web         10.0.1.17\n"))
	})

	It("prints no table and reads no subnet for an instance without network attachments", func() {
		ci.GetSpec().SetNetworkAttachments(nil)
		table, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(table).To(BeEmpty())
		Expect(subnets.filters).To(BeEmpty())
	})

	It("warns and still prints the interfaces when it can't read the subnets", func() {
		subnets.err = status.Error(codes.Unavailable, "database is down")
		table, err := describe()
		Expect(err).NotTo(HaveOccurred())
		Expect(stderr.String()).To(HavePrefix("Warning: failed to read the subnets of the compute instance: "))
		Expect(table).To(Equal(strings.Join([]string{
			"  NAME    ROLE       VIRTUAL NETWORK  SUBNET      ADDRESS",
			"  tenant  primary    -                web         10.0.1.17",
			"  net1    secondary  -                storage-a   10.200.1.9",
			"  net2    secondary  -                management",
			"",
		}, "\n")))
	})
})

var _ = Describe("Compute instance provisioning details", func() {
	condition := func(kind publicv1.ComputeInstanceConditionType, status publicv1.ConditionStatus, reason string) *publicv1.ComputeInstanceCondition {
		return &publicv1.ComputeInstanceCondition{
			Type: kind, Status: status, Reason: new(reason), Message: new("retrying after a failure"),
		}
	}
	provisioned := publicv1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED
	falseStatus := publicv1.ConditionStatus_CONDITION_STATUS_FALSE
	trueStatus := publicv1.ConditionStatus_CONDITION_STATUS_TRUE
	unspecifiedStatus := publicv1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED
	unknownStatus := publicv1.ConditionStatus(99)

	DescribeTable("uses only explicit active retry conditions",
		func(conditions []*publicv1.ComputeInstanceCondition, retry bool) {
			output := formatComputeInstance(&publicv1.ComputeInstance{Status: &publicv1.ComputeInstanceStatus{
				State:      publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING,
				Conditions: conditions,
			}})
			Expect(output).To(MatchRegexp(`State:\s+RUNNING`))
			if retry {
				Expect(output).To(MatchRegexp(`Provisioning:\s+Retrying`))
			} else {
				Expect(output).NotTo(ContainSubstring("Provisioning:"))
			}
			Expect(output).NotTo(ContainSubstring("Last Provisioning Failure"))
		},
		Entry("legacy scheduled retry", []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, "RetryScheduled")}, true),
		Entry("running retry", []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, "RetryRunning")}, true),
		Entry("true condition", []*publicv1.ComputeInstanceCondition{condition(provisioned, trueStatus, "RetryScheduled")}, false),
		Entry("unknown status", []*publicv1.ComputeInstanceCondition{condition(provisioned, unknownStatus, "RetryRunning")}, false),
		Entry("unspecified status", []*publicv1.ComputeInstanceCondition{condition(provisioned, unspecifiedStatus, "RetryRunning")}, false),
		Entry("different condition type", []*publicv1.ComputeInstanceCondition{condition(publicv1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_UNSPECIFIED, falseStatus, "RetryScheduled")}, false),
		Entry("terminal failure", []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, "ProvisioningFailed")}, false),
		Entry("free text alone", []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, "WaitingForVM")}, false),
		Entry("unknown reason", []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, "FutureReason")}, false),
		Entry("absent reason", []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, "")}, false),
		Entry("absent conditions", nil, false),
	)

	DescribeTable("shows the latest failure independently of retry",
		func(reason publicv1.ComputeInstanceProvisioningFailureReason, label, message string) {
			for _, retryReason := range []string{"RetryScheduled", "RetryRunning", "ProvisioningFailed", ""} {
				output := formatComputeInstance(&publicv1.ComputeInstance{Status: &publicv1.ComputeInstanceStatus{
					Conditions: []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, retryReason)},
					LastProvisioningFailure: &publicv1.ComputeInstanceProvisioningFailure{
						Reason: reason, Message: message, Attempt: 2,
						ObservedAt: timestamppb.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("offset", 7200))),
					},
				}})
				Expect(output).To(MatchRegexp(`Last Provisioning Failure Reason:\s+` + label + `\n`))
				Expect(output).To(MatchRegexp(`Last Provisioning Failure Message:\s+` + message + `\n`))
				Expect(output).To(MatchRegexp(`Last Provisioning Failure Attempt:\s+2\n`))
				Expect(output).To(MatchRegexp(`Last Provisioning Failure Observed At:\s+2026-01-02T01:04:05Z\n`))
				if retryReason == "RetryScheduled" || retryReason == "RetryRunning" {
					Expect(output).To(MatchRegexp(`Provisioning:\s+Retrying`))
				} else {
					Expect(output).NotTo(ContainSubstring("Provisioning:"))
				}
			}
		},
		Entry("unspecified", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_UNSPECIFIED, "UNSPECIFIED", "Internal error"),
		Entry("provider reported", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_PROVIDER_REPORTED, "PROVIDER_REPORTED", "Provisioning failed."),
		Entry("result rejected", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_RESULT_REJECTED, "RESULT_REJECTED", "Internal error"),
		Entry("timed out", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_TIMED_OUT, "TIMED_OUT", "The provisioning attempt timed out."),
		Entry("job lost", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_JOB_LOST, "JOB_LOST", "Internal error"),
		Entry("job not started", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_JOB_NOT_STARTED, "JOB_NOT_STARTED", "Internal error"),
		Entry("invalid result", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_INVALID_RESULT, "INVALID_RESULT", "Internal error"),
		Entry("provider error", publicv1.ComputeInstanceProvisioningFailureReason_COMPUTE_INSTANCE_PROVISIONING_FAILURE_REASON_PROVIDER_ERROR, "PROVIDER_ERROR", "Internal error"),
		Entry("unknown numeric value", publicv1.ComputeInstanceProvisioningFailureReason(99), "UNKNOWN:99", "Internal error"),
	)

	DescribeTable("omits missing or invalid optional failure details",
		func(failure *publicv1.ComputeInstanceProvisioningFailure) {
			output := formatComputeInstance(&publicv1.ComputeInstance{Status: &publicv1.ComputeInstanceStatus{LastProvisioningFailure: failure}})
			Expect(output).To(MatchRegexp(`Last Provisioning Failure Reason:\s+UNSPECIFIED`))
			for _, field := range []string{"Message", "Attempt", "Observed At"} {
				Expect(output).NotTo(ContainSubstring("Last Provisioning Failure " + field + ":"))
			}
			Expect(output).NotTo(ContainSubstring("Provisioning:"))
		},
		Entry("empty failure", &publicv1.ComputeInstanceProvisioningFailure{}),
		Entry("invalid timestamp", &publicv1.ComputeInstanceProvisioningFailure{ObservedAt: &timestamppb.Timestamp{Seconds: 253402300800}}),
		Entry("negative attempt", &publicv1.ComputeInstanceProvisioningFailure{Attempt: -1}),
	)

	DescribeTable("clears retry and failure after success",
		func(reason string, status publicv1.ConditionStatus) {
			instance := &publicv1.ComputeInstance{Status: &publicv1.ComputeInstanceStatus{
				Conditions:              []*publicv1.ComputeInstanceCondition{condition(provisioned, falseStatus, "RetryRunning")},
				LastProvisioningFailure: &publicv1.ComputeInstanceProvisioningFailure{Message: "Provisioning failed."},
			}}
			Expect(formatComputeInstance(instance)).To(ContainSubstring("Last Provisioning Failure"))
			instance.Status.Conditions = []*publicv1.ComputeInstanceCondition{condition(provisioned, status, reason)}
			instance.Status.LastProvisioningFailure = nil
			output := formatComputeInstance(instance)
			Expect(output).NotTo(ContainSubstring("Last Provisioning Failure"))
			Expect(output).NotTo(ContainSubstring("Provisioning:"))
		},
		Entry("waiting for VM", "WaitingForVM", falseStatus),
		Entry("provisioning storage", "ProvisioningStorage", falseStatus),
		Entry("infrastructure ready", "InfrastructureReady", publicv1.ConditionStatus_CONDITION_STATUS_TRUE),
	)

	It("retains the exact fixed message", func() {
		for _, message := range []string{"Provisioning failed.", "Internal error", "The provisioning attempt timed out."} {
			output := formatComputeInstance(&publicv1.ComputeInstance{Status: &publicv1.ComputeInstanceStatus{
				LastProvisioningFailure: &publicv1.ComputeInstanceProvisioningFailure{Message: message},
			}})
			Expect(output).To(ContainSubstring(fmt.Sprintf("%s\n", message)))
		}
	})
})

var _ = Describe("Compute instance describe help", func() {
	It("renders retry and failure examples", func() {
		cmd := Cmd()
		help.Setup(cmd)
		var output bytes.Buffer
		cmd.SetOut(&output)
		cmd.SetErr(&output)
		cmd.SetArgs([]string{"--help"})
		Expect(cmd.Execute()).To(Succeed())
		for _, text := range []string{"RetryScheduled", "RetryRunning", "ProvisioningFailed", "WaitingForVM", "ProvisioningStorage", "Last Provisioning Failure Attempt", "2026-01-02T03:04:05Z"} {
			Expect(output.String()).To(ContainSubstring(text))
		}
		Expect(output.String()).NotTo(ContainSubstring("{{"))
	})
})
