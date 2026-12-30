/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type computeInstanceClients struct {
	instances      publicv1.ComputeInstancesClient
	catalogItems   publicv1.ComputeInstanceCatalogItemsClient
	diskImages     publicv1.DiskImagesClient
	projects       publicv1.ProjectsClient
	instanceTypes  publicv1.InstanceTypesClient
	storageTiers   publicv1.StorageTiersClient
	subnets        publicv1.SubnetsClient
	securityGroups publicv1.SecurityGroupsClient
}

func newComputeInstanceClients(deps ServerDeps) computeInstanceClients {
	return computeInstanceClients{
		instances:      deps.ComputeInstancesClient,
		catalogItems:   deps.ComputeInstanceCatalogItemsClient,
		diskImages:     deps.DiskImagesClient,
		projects:       deps.ProjectsClient,
		instanceTypes:  deps.InstanceTypesClient,
		storageTiers:   deps.StorageTiersClient,
		subnets:        deps.SubnetsClient,
		securityGroups: deps.SecurityGroupsClient,
	}
}

// CreateComputeInstanceInput creates a compute instance from a published catalog item.
// The catalog item is intentionally required in this MCP phase so the server can
// enforce its policy-controlled defaults and permitted overrides.
type CreateComputeInstanceInput struct {
	Name               string                                  `json:"name" jsonschema:"name for the new compute instance"`
	CatalogItem        string                                  `json:"catalog_item" jsonschema:"ID of the compute instance catalog item"`
	DiskImageID        string                                  `json:"disk_image_id,omitempty" jsonschema:"optional ID from list_resources(disk_image); omit to use catalog or template defaults; the catalog item must permit the override"`
	ProjectID          string                                  `json:"project_id,omitempty" jsonschema:"optional ID from list_resources(project); omit to use the caller's default Project"`
	InstanceTypeID     string                                  `json:"instance_type_id,omitempty" jsonschema:"optional ID from list_resources(instance_type); the catalog item must permit the override"`
	BootDisk           *ComputeInstanceBootDiskInput           `json:"boot_disk,omitempty" jsonschema:"optional object with size_gib and/or storage_tier_id; example: {\"size_gib\":20,\"storage_tier_id\":\"<storage-tier-id>\"}; copy the ID from list_resources(storage_tier), not its name or a nested storageTier object; omit to use catalog defaults; the catalog item must permit each supplied field"`
	NetworkAttachments []ComputeInstanceNetworkAttachmentInput `json:"network_attachments,omitempty" jsonschema:"optional array of objects, at most 8 attachments, one per network interface; example: [{\"subnet_id\":\"subnet-id\",\"security_group_ids\":[\"security-group-id\"]}]; at most one uses a VirtualNetwork with interface role primary, and without one the tenant default network is added; omit to use the catalog or tenant default network"`
}

const (
	maxNetworkAttachments      = 8
	maxPreflightSecurityGroups = 100
)

// ComputeInstanceBootDiskInput selects values already visible through
// list_resources. Omitted fields stay absent so the catalog item's defaults
// and locked values remain authoritative.
type ComputeInstanceBootDiskInput struct {
	SizeGiB       *int32 `json:"size_gib,omitempty" jsonschema:"optional boot disk size in GiB; must be greater than zero"`
	StorageTierID string `json:"storage_tier_id,omitempty" jsonschema:"optional ID from list_resources(storage_tier)"`
}

// ComputeInstanceNetworkAttachmentInput is one NIC. Subnet and security group
// IDs must come from the caller's tenant-visible list_resources results.
type ComputeInstanceNetworkAttachmentInput struct {
	SubnetID         string   `json:"subnet_id,omitempty" jsonschema:"optional ID from list_resources(subnet); omit to use the tenant default Subnet"`
	SecurityGroupIDs []string `json:"security_group_ids,omitempty" jsonschema:"IDs from list_resources(security_group); optional only when the Subnet is in the tenant default VirtualNetwork"`
}

type CreateComputeInstanceOutput struct {
	writeResult

	ID      string `json:"id"`
	Version int32  `json:"version"`
	State   string `json:"state"`
}

type UpdateComputeInstanceInput struct {
	ID             string `json:"id" jsonschema:"compute instance ID from get_resource"`
	Version        int32  `json:"version" jsonschema:"current metadata.version from get_resource; must be greater than zero"`
	InstanceTypeID string `json:"instance_type_id,omitempty" jsonschema:"optional ID from list_resources(instance_type); the catalog item must permit the update"`
	RunStrategy    string `json:"run_strategy,omitempty" jsonschema:"optional run strategy: ALWAYS or HALTED"`
}

type UpdateComputeInstanceOutput struct {
	writeResult

	ID       string   `json:"id"`
	Version  int32    `json:"version"`
	State    string   `json:"state"`
	Warnings []string `json:"warnings,omitempty"`
}

type SetComputeInstancePowerInput struct {
	ID      string `json:"id" jsonschema:"compute instance ID from get_resource"`
	Version int32  `json:"version" jsonschema:"current metadata.version from get_resource; must be greater than zero"`
	Action  string `json:"action" jsonschema:"power action: start or stop"`
}

type SetComputeInstancePowerOutput struct {
	writeResult

	ID          string `json:"id"`
	Version     int32  `json:"version"`
	State       string `json:"state"`
	RunStrategy string `json:"run_strategy"`
}

type RestartComputeInstanceInput struct {
	ID      string `json:"id" jsonschema:"compute instance ID from get_resource"`
	Version int32  `json:"version" jsonschema:"current metadata.version from get_resource; must be greater than zero"`
}

type RestartComputeInstanceOutput struct {
	writeResult

	ID                 string `json:"id"`
	Version            int32  `json:"version"`
	State              string `json:"state"`
	RestartRequestedAt string `json:"restart_requested_at"`
}

type DeleteComputeInstanceInput struct {
	ID string `json:"id" jsonschema:"compute instance ID"`
}

type DeleteComputeInstanceOutput struct {
	writeResult

	ID string `json:"id"`
}

func handleCreateComputeInstance(
	clients computeInstanceClients,
) mcp.ToolHandlerFor[CreateComputeInstanceInput, CreateComputeInstanceOutput] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input CreateComputeInstanceInput,
	) (*mcp.CallToolResult, CreateComputeInstanceOutput, error) {
		var err error
		input, err = normalizeCreateComputeInstanceInput(input)
		if err != nil {
			return nil, CreateComputeInstanceOutput{}, safeInvalidRequestError(err)
		}
		spec, err := computeInstanceSpecFromInput(input)
		if err != nil {
			return nil, CreateComputeInstanceOutput{}, safeInvalidRequestError(err)
		}
		ctx, cancel := toolCallContext(ctx)
		defer cancel()
		ctx, err = forwardAPIToken(ctx, req)
		if err != nil {
			return nil, CreateComputeInstanceOutput{}, err
		}
		project, err := preflightCreateComputeInstancePrerequisites(ctx, clients, input, spec)
		if err != nil {
			return nil, CreateComputeInstanceOutput{}, err
		}
		metadata := publicv1.Metadata_builder{Name: input.Name}
		if project != nil {
			metadata.Tenant = project.GetMetadata().GetTenant()
			metadata.Project = project.GetMetadata().GetName()
		}
		createID := uuid.NewString()
		response, err := clients.instances.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Id:       createID,
				Metadata: metadata.Build(),
				Spec:     spec,
			}.Build(),
		}.Build())
		if err != nil {
			if !isDefiniteComputeInstanceCreateError(err) {
				verificationCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), toolCallTimeout)
				defer cancel()
				verified, getErr := clients.instances.Get(verificationCtx,
					publicv1.ComputeInstancesGetRequest_builder{Id: createID}.Build(),
				)
				if getErr == nil && verified != nil && verified.GetObject() != nil &&
					verified.GetObject().GetId() == createID {
					created := verified.GetObject()
					output := CreateComputeInstanceOutput{
						ID:      created.GetId(),
						Version: created.GetMetadata().GetVersion(),
						State:   created.GetStatus().GetState().String(),
					}
					output.setOriginalGRPCCode(status.Code(err).String())
					return nil, output, nil
				}
				unknownOutcome := safeUnknownOutcomeError("ComputeInstance", createID)
				setOriginalGRPCCode(unknownOutcome, status.Code(err).String())
				return nil, CreateComputeInstanceOutput{}, unknownOutcome
			}
			return nil, CreateComputeInstanceOutput{}, safeComputeInstanceWriteAPIError(err)
		}
		created := response.GetObject()
		return nil, CreateComputeInstanceOutput{
			ID:      created.GetId(),
			Version: created.GetMetadata().GetVersion(),
			State:   created.GetStatus().GetState().String(),
		}, nil
	}
}

func isDefiniteComputeInstanceCreateError(err error) bool {
	// ResourceExhausted can follow a committed Create when its response exceeds
	// the client receive limit, so Create must verify that outcome by ID.
	switch status.Code(err) {
	case codes.InvalidArgument,
		codes.Unauthenticated,
		codes.PermissionDenied,
		codes.NotFound,
		codes.AlreadyExists,
		codes.Aborted,
		codes.FailedPrecondition,
		codes.Unimplemented:
		return true
	default:
		return false
	}
}

// preflightCreateComputeInstancePrerequisites verifies the caller-visible resources and copies
// their stored tenants into full references so ID lookups resolve in the selected scopes.
func preflightCreateComputeInstancePrerequisites(
	ctx context.Context,
	clients computeInstanceClients,
	input CreateComputeInstanceInput,
	spec *publicv1.ComputeInstanceSpec,
) (*publicv1.Project, error) {
	catalogResponse, err := clients.catalogItems.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{
		Id: input.CatalogItem,
	}.Build())
	if err != nil {
		return nil, safePrerequisiteError("catalog item", input.CatalogItem, err)
	}
	if !catalogResponse.GetObject().GetPublished() {
		return nil, safeInvalidRequestError(fmt.Errorf(
			"catalog item %s is not published", input.CatalogItem,
		))
	}
	spec.GetCatalogItem().SetTenant(catalogResponse.GetObject().GetMetadata().GetTenant())

	if input.DiskImageID != "" {
		imageResponse, imageErr := clients.diskImages.Get(ctx, publicv1.DiskImagesGetRequest_builder{
			Id: input.DiskImageID,
		}.Build())
		if imageErr != nil {
			return nil, safePrerequisiteError("disk image", input.DiskImageID, imageErr)
		}
		if imageResponse.GetObject().GetSpec().GetLifecycle() == publicv1.DiskImageLifecycle_DISK_IMAGE_LIFECYCLE_OBSOLETE {
			return nil, safeInvalidRequestError(fmt.Errorf(
				"disk image %s is obsolete", input.DiskImageID,
			))
		}
		spec.GetDiskImage().SetTenant(imageResponse.GetObject().GetMetadata().GetTenant())
	}

	var selectedProject *publicv1.Project
	if input.ProjectID != "" {
		filter := fmt.Sprintf("this.id == %q", input.ProjectID)
		projectResponse, projectErr := clients.projects.List(ctx, publicv1.ProjectsListRequest_builder{
			Filter: &filter,
		}.Build())
		if projectErr != nil {
			return nil, safePrerequisiteError("Project", input.ProjectID, projectErr)
		}
		if len(projectResponse.GetItems()) != 1 {
			return nil, safePrerequisiteError(
				"Project", input.ProjectID, status.Error(codes.NotFound, "project is not visible"),
			)
		}
		project := projectResponse.GetItems()[0]
		if project.GetStatus().GetState() != publicv1.ProjectState_PROJECT_STATE_ACTIVE {
			return nil, safeInvalidRequestError(fmt.Errorf(
				"project %s is not active", input.ProjectID,
			))
		}
		selectedProject = project
	}

	if input.InstanceTypeID != "" {
		instanceTypeResponse, instanceTypeErr := clients.instanceTypes.Get(ctx, publicv1.InstanceTypesGetRequest_builder{
			Id: input.InstanceTypeID,
		}.Build())
		if instanceTypeErr != nil {
			return nil, safePrerequisiteError("instance type", input.InstanceTypeID, instanceTypeErr)
		}
		spec.GetInstanceType().SetTenant(instanceTypeResponse.GetObject().GetMetadata().GetTenant())
	}
	if input.BootDisk != nil && input.BootDisk.StorageTierID != "" {
		_, storageTierErr := clients.storageTiers.Get(ctx, publicv1.StorageTiersGetRequest_builder{
			Id: input.BootDisk.StorageTierID,
		}.Build())
		if storageTierErr != nil {
			return nil, safePrerequisiteError("storage tier", input.BootDisk.StorageTierID, storageTierErr)
		}
	}

	securityGroupIDs := make([]string, 0)
	for _, attachment := range input.NetworkAttachments {
		securityGroupIDs = append(securityGroupIDs, attachment.SecurityGroupIDs...)
	}
	if len(securityGroupIDs) > 0 {
		uniqueSecurityGroupIDs := make([]string, 0, len(securityGroupIDs))
		seenSecurityGroupIDs := make(map[string]struct{}, len(securityGroupIDs))
		for _, securityGroupID := range securityGroupIDs {
			if _, exists := seenSecurityGroupIDs[securityGroupID]; exists {
				continue
			}
			seenSecurityGroupIDs[securityGroupID] = struct{}{}
			uniqueSecurityGroupIDs = append(uniqueSecurityGroupIDs, securityGroupID)
		}
		if len(uniqueSecurityGroupIDs) > maxPreflightSecurityGroups {
			return nil, safeInvalidRequestError(fmt.Errorf(
				"network_attachments must reference at most %d unique security groups", maxPreflightSecurityGroups,
			))
		}
		quotedSecurityGroupIDs := make([]string, len(uniqueSecurityGroupIDs))
		for i, securityGroupID := range uniqueSecurityGroupIDs {
			quotedSecurityGroupIDs[i] = fmt.Sprintf("%q", securityGroupID)
		}
		filter := fmt.Sprintf("this.id in [%s]", strings.Join(quotedSecurityGroupIDs, ","))
		limit := int32(maxPreflightSecurityGroups)
		response, listErr := clients.securityGroups.List(ctx, publicv1.SecurityGroupsListRequest_builder{
			Filter: &filter,
			Limit:  &limit,
		}.Build())
		if listErr != nil {
			return nil, safePrerequisiteError("SecurityGroup", uniqueSecurityGroupIDs[0], listErr)
		}
		visibleSecurityGroups := make(map[string]struct{}, len(response.GetItems()))
		for _, securityGroup := range response.GetItems() {
			visibleSecurityGroups[securityGroup.GetId()] = struct{}{}
		}
		for _, securityGroupID := range uniqueSecurityGroupIDs {
			if _, visible := visibleSecurityGroups[securityGroupID]; !visible {
				return nil, safePrerequisiteError(
					"SecurityGroup", securityGroupID, status.Error(codes.NotFound, "security group is not visible"),
				)
			}
		}
	}

	for _, attachment := range input.NetworkAttachments {
		if attachment.SubnetID == "" {
			continue
		}
		_, subnetErr := clients.subnets.Get(ctx, publicv1.SubnetsGetRequest_builder{
			Id: attachment.SubnetID,
		}.Build())
		if subnetErr != nil {
			return nil, safePrerequisiteError("Subnet", attachment.SubnetID, subnetErr)
		}
	}

	return selectedProject, nil
}

func normalizeCreateComputeInstanceInput(input CreateComputeInstanceInput) (CreateComputeInstanceInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.CatalogItem = strings.TrimSpace(input.CatalogItem)
	input.DiskImageID = strings.TrimSpace(input.DiskImageID)
	input.ProjectID = strings.TrimSpace(input.ProjectID)
	input.InstanceTypeID = strings.TrimSpace(input.InstanceTypeID)
	if input.Name == "" {
		return CreateComputeInstanceInput{}, fmt.Errorf("name is required")
	}
	if input.CatalogItem == "" {
		return CreateComputeInstanceInput{}, fmt.Errorf("catalog_item is required")
	}
	if input.BootDisk != nil {
		input.BootDisk = &ComputeInstanceBootDiskInput{
			SizeGiB:       input.BootDisk.SizeGiB,
			StorageTierID: strings.TrimSpace(input.BootDisk.StorageTierID),
		}
	}
	if input.NetworkAttachments != nil {
		attachments := make([]ComputeInstanceNetworkAttachmentInput, len(input.NetworkAttachments))
		for i, attachment := range input.NetworkAttachments {
			attachment.SubnetID = strings.TrimSpace(attachment.SubnetID)
			securityGroupIDs := make([]string, len(attachment.SecurityGroupIDs))
			for j, securityGroupID := range attachment.SecurityGroupIDs {
				securityGroupIDs[j] = strings.TrimSpace(securityGroupID)
			}
			attachment.SecurityGroupIDs = securityGroupIDs
			attachments[i] = attachment
		}
		input.NetworkAttachments = attachments
	}
	return input, nil
}

func computeInstanceSpecFromInput(input CreateComputeInstanceInput) (*publicv1.ComputeInstanceSpec, error) {
	builder := publicv1.ComputeInstanceSpec_builder{
		CatalogItem: publicv1.ComputeInstanceCatalogItemReference_builder{Id: input.CatalogItem}.Build(),
	}
	if instanceTypeID := strings.TrimSpace(input.InstanceTypeID); instanceTypeID != "" {
		builder.InstanceType = publicv1.InstanceTypeReference_builder{Id: instanceTypeID}.Build()
	}
	if diskImageID := strings.TrimSpace(input.DiskImageID); diskImageID != "" {
		builder.DiskImage = publicv1.DiskImageReference_builder{Id: diskImageID}.Build()
	}
	if input.BootDisk != nil {
		bootDisk, err := computeInstanceBootDiskFromInput(*input.BootDisk)
		if err != nil {
			return nil, err
		}
		builder.BootDisk = bootDisk
	}
	if input.NetworkAttachments != nil {
		attachments, err := computeInstanceNetworkAttachmentsFromInput(input.NetworkAttachments)
		if err != nil {
			return nil, err
		}
		builder.NetworkAttachments = attachments
	}
	return builder.Build(), nil
}

func computeInstanceBootDiskFromInput(input ComputeInstanceBootDiskInput) (*publicv1.ComputeInstanceDisk, error) {
	storageTierID := strings.TrimSpace(input.StorageTierID)
	if input.SizeGiB == nil && storageTierID == "" {
		return nil, fmt.Errorf("boot_disk must include size_gib and/or storage_tier_id")
	}
	if input.SizeGiB != nil && *input.SizeGiB <= 0 {
		return nil, fmt.Errorf("boot_disk.size_gib must be greater than zero")
	}
	builder := publicv1.ComputeInstanceDisk_builder{SizeGib: input.SizeGiB}
	if storageTierID != "" {
		builder.StorageTier = publicv1.StorageTierReference_builder{Id: storageTierID}.Build()
	}
	return builder.Build(), nil
}

func computeInstanceNetworkAttachmentsFromInput(input []ComputeInstanceNetworkAttachmentInput) ([]*publicv1.ComputeNetworkAttachment, error) {
	// An empty list means the tenant defaults, like an omitted one.
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > maxNetworkAttachments {
		return nil, fmt.Errorf("network_attachments must contain at most %d attachments", maxNetworkAttachments)
	}
	attachments := make([]*publicv1.ComputeNetworkAttachment, len(input))
	for i, attachment := range input {
		// An omitted subnet_id means the tenant's default Subnet.
		subnetID := strings.TrimSpace(attachment.SubnetID)
		securityGroups := make([]*publicv1.SecurityGroupLocalReference, len(attachment.SecurityGroupIDs))
		for j, securityGroupID := range attachment.SecurityGroupIDs {
			securityGroupID = strings.TrimSpace(securityGroupID)
			if securityGroupID == "" {
				return nil, fmt.Errorf("network_attachments[%d].security_group_ids[%d] is required", i, j)
			}
			securityGroups[j] = publicv1.SecurityGroupLocalReference_builder{Id: securityGroupID}.Build()
		}
		builder := publicv1.ComputeNetworkAttachment_builder{SecurityGroups: securityGroups}
		if subnetID != "" {
			builder.Subnet = publicv1.SubnetLocalReference_builder{Id: subnetID}.Build()
		}
		attachments[i] = builder.Build()
	}
	return attachments, nil
}

// handleUpdateComputeInstance applies catalog-policy-approved fields to a versioned instance.
func handleUpdateComputeInstance(
	clients computeInstanceClients,
) mcp.ToolHandlerFor[UpdateComputeInstanceInput, UpdateComputeInstanceOutput] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input UpdateComputeInstanceInput,
	) (*mcp.CallToolResult, UpdateComputeInstanceOutput, error) {
		var err error
		input, err = normalizeUpdateComputeInstanceInput(input)
		if err != nil {
			return nil, UpdateComputeInstanceOutput{}, safeInvalidRequestError(err)
		}
		ctx, cancel := toolCallContext(ctx)
		defer cancel()
		ctx, err = forwardAPIToken(ctx, req)
		if err != nil {
			return nil, UpdateComputeInstanceOutput{}, err
		}

		current, err := getComputeInstanceAtVersion(ctx, clients.instances, input.ID, input.Version)
		if err != nil {
			return nil, UpdateComputeInstanceOutput{}, err
		}

		catalogItemID := current.GetSpec().GetCatalogItem().GetId()
		if catalogItemID != "" {
			catalogResponse, catalogErr := clients.catalogItems.Get(ctx,
				publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
			if catalogErr != nil {
				return nil, UpdateComputeInstanceOutput{}, safePrerequisiteError("catalog item", catalogItemID, catalogErr)
			}
			if err := validateUpdateAgainstCatalogItem(input, catalogResponse.GetObject().GetFields()); err != nil {
				return nil, UpdateComputeInstanceOutput{}, err
			}
		}

		var instanceTypeTenant string
		if input.InstanceTypeID != "" {
			instanceTypeResponse, instanceTypeErr := clients.instanceTypes.Get(ctx, publicv1.InstanceTypesGetRequest_builder{
				Id: input.InstanceTypeID,
			}.Build())
			if instanceTypeErr != nil {
				return nil, UpdateComputeInstanceOutput{}, safePrerequisiteError(
					"instance type", input.InstanceTypeID, instanceTypeErr,
				)
			}
			instanceTypeTenant = instanceTypeResponse.GetObject().GetMetadata().GetTenant()
		}
		paths := make([]string, 0, 2)
		metadata := publicv1.Metadata_builder{Version: input.Version}
		spec := publicv1.ComputeInstanceSpec_builder{}
		if input.InstanceTypeID != "" {
			paths = append(paths, "spec.instance_type")
			spec.InstanceType = publicv1.InstanceTypeReference_builder{
				Id: input.InstanceTypeID, Tenant: instanceTypeTenant,
			}.Build()
		}
		if input.RunStrategy != "" {
			paths = append(paths, "spec.run_strategy")
			spec.RunStrategy = parseComputeInstanceRunStrategy(input.RunStrategy).Enum()
		}
		response, err := clients.instances.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Id:       input.ID,
				Metadata: metadata.Build(),
				Spec:     spec.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
			Lock:       true,
		}.Build())
		if err != nil {
			if status.Code(err) == codes.Aborted {
				return nil, UpdateComputeInstanceOutput{}, safeStaleVersionError()
			}
			if status.Code(err) == codes.FailedPrecondition {
				return nil, UpdateComputeInstanceOutput{}, safeUpdatePreconditionError()
			}
			return nil, UpdateComputeInstanceOutput{}, safeComputeInstanceWriteAPIError(err)
		}
		updated := response.GetObject()
		updatedID := updated.GetId()
		if updatedID == "" {
			updatedID = input.ID
		}
		return nil, UpdateComputeInstanceOutput{
			ID:       updatedID,
			Version:  updated.GetMetadata().GetVersion(),
			State:    updated.GetStatus().GetState().String(),
			Warnings: response.GetWarnings(),
		}, nil
	}
}

func safeUpdatePreconditionError() error {
	envelope := newToolError(
		"conflict",
		"FailedPrecondition",
		"The update conflicts with the current compute instance state.",
		false,
	)
	envelope.Details = []string{
		"Choose an available instance type with the same GPU configuration.",
	}
	return envelope
}

// getComputeInstanceAtVersion returns the instance only when its version matches the caller's view.
func getComputeInstanceAtVersion(
	ctx context.Context, client publicv1.ComputeInstancesClient, id string, version int32,
) (*publicv1.ComputeInstance, error) {
	response, err := client.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: id}.Build())
	if err != nil {
		return nil, safePrerequisiteError("ComputeInstance", id, err)
	}
	current := response.GetObject()
	if current.GetMetadata().GetVersion() != version {
		return nil, safeStaleVersionError()
	}
	return current, nil
}

// nextComputeInstanceRestartRequestedAt advances past both the request and its acknowledgment,
// which can still exist after Stop withdraws the request.
func nextComputeInstanceRestartRequestedAt(
	now time.Time, requested, acknowledged *timestamppb.Timestamp,
) *timestamppb.Timestamp {
	next := now.UTC().Truncate(time.Second)
	for _, previous := range []*timestamppb.Timestamp{requested, acknowledged} {
		if previous != nil && !next.After(previous.AsTime()) {
			next = previous.AsTime().UTC().Truncate(time.Second).Add(time.Second)
		}
	}
	return timestamppb.New(next)
}

// safeComputeInstanceUpdateError maps public update failures to stable MCP errors.
func safeComputeInstanceUpdateError(err error) error {
	if status.Code(err) == codes.Aborted {
		return safeStaleVersionError()
	}
	if status.Code(err) == codes.FailedPrecondition {
		return safeUpdatePreconditionError()
	}
	return safePublicAPIError(err)
}

// handleSetComputeInstancePower changes run strategy after checking catalog-item policy.
func handleSetComputeInstancePower(
	clients computeInstanceClients,
) mcp.ToolHandlerFor[SetComputeInstancePowerInput, SetComputeInstancePowerOutput] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input SetComputeInstancePowerInput,
	) (*mcp.CallToolResult, SetComputeInstancePowerOutput, error) {
		var err error
		input, err = normalizeSetComputeInstancePowerInput(input)
		if err != nil {
			return nil, SetComputeInstancePowerOutput{}, safeInvalidRequestError(err)
		}
		ctx, cancel := toolCallContext(ctx)
		defer cancel()
		ctx, err = forwardAPIToken(ctx, req)
		if err != nil {
			return nil, SetComputeInstancePowerOutput{}, err
		}
		current, err := getComputeInstanceAtVersion(ctx, clients.instances, input.ID, input.Version)
		if err != nil {
			return nil, SetComputeInstancePowerOutput{}, err
		}

		runStrategy := publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS
		if input.Action == "stop" {
			runStrategy = publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED
		}
		catalogItemID := current.GetSpec().GetCatalogItem().GetId()
		if catalogItemID != "" {
			catalogResponse, catalogErr := clients.catalogItems.Get(ctx,
				publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: catalogItemID}.Build())
			if catalogErr != nil {
				return nil, SetComputeInstancePowerOutput{}, safePrerequisiteError(
					"catalog item", catalogItemID, catalogErr,
				)
			}
			if err := validateUpdateAgainstCatalogItem(UpdateComputeInstanceInput{
				RunStrategy: computeInstanceRunStrategyName(runStrategy),
			}, catalogResponse.GetObject().GetFields()); err != nil {
				return nil, SetComputeInstancePowerOutput{}, err
			}
		}

		response, err := clients.instances.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Id:       input.ID,
				Metadata: publicv1.Metadata_builder{Version: input.Version}.Build(),
				Spec: publicv1.ComputeInstanceSpec_builder{
					RunStrategy: runStrategy.Enum(),
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.run_strategy"}},
			Lock:       true,
		}.Build())
		if err != nil {
			return nil, SetComputeInstancePowerOutput{}, safeComputeInstanceUpdateError(err)
		}
		updated := response.GetObject()
		updatedID := updated.GetId()
		if updatedID == "" {
			updatedID = input.ID
		}
		return nil, SetComputeInstancePowerOutput{
			ID:          updatedID,
			Version:     updated.GetMetadata().GetVersion(),
			State:       updated.GetStatus().GetState().String(),
			RunStrategy: computeInstanceRunStrategyName(updated.GetSpec().GetRunStrategy()),
		}, nil
	}
}

// handleRestartComputeInstance advances the restart signal using a version-locked update.
func handleRestartComputeInstance(
	client publicv1.ComputeInstancesClient,
) mcp.ToolHandlerFor[RestartComputeInstanceInput, RestartComputeInstanceOutput] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input RestartComputeInstanceInput,
	) (*mcp.CallToolResult, RestartComputeInstanceOutput, error) {
		var err error
		input, err = normalizeRestartComputeInstanceInput(input)
		if err != nil {
			return nil, RestartComputeInstanceOutput{}, safeInvalidRequestError(err)
		}
		ctx, cancel := toolCallContext(ctx)
		defer cancel()
		ctx, err = forwardAPIToken(ctx, req)
		if err != nil {
			return nil, RestartComputeInstanceOutput{}, err
		}
		current, err := getComputeInstanceAtVersion(ctx, client, input.ID, input.Version)
		if err != nil {
			return nil, RestartComputeInstanceOutput{}, err
		}

		restartRequestedAt := nextComputeInstanceRestartRequestedAt(
			time.Now(), current.GetSpec().GetRestartRequestedAt(), current.GetStatus().GetLastRestartedAt(),
		)
		response, err := client.Update(ctx, publicv1.ComputeInstancesUpdateRequest_builder{
			Object: publicv1.ComputeInstance_builder{
				Id:       input.ID,
				Metadata: publicv1.Metadata_builder{Version: input.Version}.Build(),
				Spec: publicv1.ComputeInstanceSpec_builder{
					RestartRequestedAt: restartRequestedAt,
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.restart_requested_at"}},
			Lock:       true,
		}.Build())
		if err != nil {
			if status.Code(err) == codes.FailedPrecondition {
				envelope := newToolError("conflict", "FailedPrecondition",
					"The restart conflicts with the current compute instance state.", false)
				envelope.Details = []string{
					"If the desired run strategy is HALTED, start the instance before requesting a restart.",
				}
				return nil, RestartComputeInstanceOutput{}, envelope
			}
			return nil, RestartComputeInstanceOutput{}, safeComputeInstanceUpdateError(err)
		}
		updated := response.GetObject()
		updatedID := updated.GetId()
		if updatedID == "" {
			updatedID = input.ID
		}
		updatedRestartRequestedAt := updated.GetSpec().GetRestartRequestedAt()
		if updatedRestartRequestedAt == nil {
			updatedRestartRequestedAt = restartRequestedAt
		}
		return nil, RestartComputeInstanceOutput{
			ID:                 updatedID,
			Version:            updated.GetMetadata().GetVersion(),
			State:              updated.GetStatus().GetState().String(),
			RestartRequestedAt: updatedRestartRequestedAt.AsTime().UTC().Format(time.RFC3339Nano),
		}, nil
	}
}

// normalizeSetComputeInstancePowerInput trims identifiers and validates the requested power action.
func normalizeSetComputeInstancePowerInput(input SetComputeInstancePowerInput) (SetComputeInstancePowerInput, error) {
	input.ID = strings.TrimSpace(input.ID)
	input.Action = strings.ToLower(strings.TrimSpace(input.Action))
	if input.ID == "" {
		return SetComputeInstancePowerInput{}, fmt.Errorf("id is required")
	}
	if input.Version < 1 {
		return SetComputeInstancePowerInput{}, fmt.Errorf("version must be greater than zero")
	}
	if input.Action != "start" && input.Action != "stop" {
		return SetComputeInstancePowerInput{}, fmt.Errorf("action must be start or stop")
	}
	return input, nil
}

// normalizeRestartComputeInstanceInput trims the identifier and requires a current version.
func normalizeRestartComputeInstanceInput(input RestartComputeInstanceInput) (RestartComputeInstanceInput, error) {
	input.ID = strings.TrimSpace(input.ID)
	if input.ID == "" {
		return RestartComputeInstanceInput{}, fmt.Errorf("id is required")
	}
	if input.Version < 1 {
		return RestartComputeInstanceInput{}, fmt.Errorf("version must be greater than zero")
	}
	return input, nil
}

// computeInstanceRunStrategyName returns the stable API name for a run strategy.
func computeInstanceRunStrategyName(value publicv1.ComputeInstanceRunStrategy) string {
	switch value {
	case publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS:
		return "ALWAYS"
	case publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED:
		return "HALTED"
	default:
		return "UNSPECIFIED"
	}
}

func normalizeUpdateComputeInstanceInput(input UpdateComputeInstanceInput) (UpdateComputeInstanceInput, error) {
	input.ID = strings.TrimSpace(input.ID)
	input.InstanceTypeID = strings.TrimSpace(input.InstanceTypeID)
	input.RunStrategy = strings.ToUpper(strings.TrimSpace(input.RunStrategy))
	if input.ID == "" {
		return UpdateComputeInstanceInput{}, fmt.Errorf("id is required")
	}
	if input.Version < 1 {
		return UpdateComputeInstanceInput{}, fmt.Errorf("version must be greater than zero")
	}
	if input.InstanceTypeID == "" && input.RunStrategy == "" {
		return UpdateComputeInstanceInput{}, fmt.Errorf("at least one supported update field is required")
	}
	if input.RunStrategy != "" && parseComputeInstanceRunStrategy(input.RunStrategy) ==
		publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_UNSPECIFIED {
		return UpdateComputeInstanceInput{}, fmt.Errorf(
			"run_strategy must be ALWAYS or HALTED",
		)
	}
	return input, nil
}

func parseComputeInstanceRunStrategy(value string) publicv1.ComputeInstanceRunStrategy {
	switch value {
	case "ALWAYS":
		return publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS
	case "HALTED":
		return publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED
	default:
		return publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_UNSPECIFIED
	}
}

func validateUpdateAgainstCatalogItem(
	input UpdateComputeInstanceInput, fields *publicv1.ComputeInstanceCatalogItemFields,
) error {
	if fields == nil {
		return nil
	}
	if input.InstanceTypeID != "" && fields.GetInstanceType().HasLocked() {
		return safeInvalidRequestError(fmt.Errorf("instance_type is locked by the selected catalog item"))
	}
	if input.RunStrategy != "" && fields.GetRunStrategy().HasLocked() {
		return safeInvalidRequestError(fmt.Errorf("run_strategy is locked by the selected catalog item"))
	}
	return nil
}

func handleDeleteComputeInstance(
	client publicv1.ComputeInstancesClient,
) mcp.ToolHandlerFor[DeleteComputeInstanceInput, DeleteComputeInstanceOutput] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input DeleteComputeInstanceInput,
	) (*mcp.CallToolResult, DeleteComputeInstanceOutput, error) {
		var err error
		input.ID = strings.TrimSpace(input.ID)
		if input.ID == "" {
			return nil, DeleteComputeInstanceOutput{}, safeInvalidRequestError(
				fmt.Errorf("id is required"),
			)
		}
		ctx, cancel := toolCallContext(ctx)
		defer cancel()
		ctx, err = forwardAPIToken(ctx, req)
		if err != nil {
			return nil, DeleteComputeInstanceOutput{}, err
		}
		_, err = client.Delete(ctx, publicv1.ComputeInstancesDeleteRequest_builder{Id: input.ID}.Build())
		if err != nil {
			return nil, DeleteComputeInstanceOutput{}, safeComputeInstanceWriteAPIError(err)
		}
		return nil, DeleteComputeInstanceOutput{ID: input.ID}, nil
	}
}

// safeComputeInstanceWriteAPIError maps write errors to safe MCP envelopes.
func safeComputeInstanceWriteAPIError(err error) error {
	originalCode := status.Code(err).String()
	if reference, ok := missingSecretReferenceFromAPIError(err); ok {
		safeError := safeMissingSecretReferenceError(reference)
		setOriginalGRPCCode(safeError, originalCode)
		return safeError
	}
	safeError := safePublicAPIError(err)
	setOriginalGRPCCode(safeError, originalCode)
	return safeError
}
