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
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"slices"
	"strings"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// networkAttachmentRequest is the network attachment field of a workload create, before defaulting.
type networkAttachmentRequest struct {
	// tenant and project are the scope of the Subnets and SecurityGroups the field references: the tenant and project
	// of the workload. For a CaaS worker BareMetalInstance (tenant system) they are the tenant and project of the
	// Cluster.
	tenant  string
	project string

	// subnetsDao and securityGroupsDao resolve the explicit references. A workload server passes its caller-scoped
	// DAOs, so a reference resolves only to a record the caller sees in the workload's tenant and project. The CaaS
	// worker path passes the guard DAOs. Tenant defaults are read with the caller-scoped DAO: the tenant's default
	// project is always visible for a tenant the caller can access.
	subnetsDao        *dao.GenericDAO[*privatev1.Subnet]
	securityGroupsDao *dao.GenericDAO[*privatev1.SecurityGroup]

	// subnet is the requested Subnet; nil or empty selects the tenant's default Subnet.
	subnet *privatev1.SubnetLocalReference

	// securityGroups are the requested SecurityGroups; empty selects the tenant's default SecurityGroup when the
	// Subnet is in the tenant's default VirtualNetwork.
	securityGroups []*privatev1.SecurityGroupLocalReference

	// automaticGroupOwner is the ID of the Cluster whose automatic SecurityGroup the field may select (CaaS workers).
	// Empty means that no automatic SecurityGroup may be selected.
	automaticGroupOwner string

	// source names the field in error messages, for example "spec.network_attachments[0]".
	source string
}

// networkAttachmentResolution is one resolved network attachment: one Subnet and at least one SecurityGroup, in one
// VirtualNetwork. lockNetworkAttachments locks them and checkAttachmentResolution checks that they are READY.
type networkAttachmentResolution struct {
	request        networkAttachmentRequest
	subnet         *privatev1.Subnet
	virtualNetwork *privatev1.VirtualNetwork
	securityGroups []*privatev1.SecurityGroup
	usedDefaults   bool
}

func (r *networkAttachmentResolution) subnetReference() *privatev1.SubnetLocalReference {
	return privatev1.SubnetLocalReference_builder{
		Id:   r.subnet.GetId(),
		Name: r.subnet.GetMetadata().GetName(),
	}.Build()
}

func (r *networkAttachmentResolution) securityGroupReferences() []*privatev1.SecurityGroupLocalReference {
	result := make([]*privatev1.SecurityGroupLocalReference, len(r.securityGroups))
	for i, group := range r.securityGroups {
		result[i] = privatev1.SecurityGroupLocalReference_builder{
			Id:   group.GetId(),
			Name: group.GetMetadata().GetName(),
		}.Build()
	}
	return result
}

func (r *networkAttachmentResolution) securityGroupIDs() []string {
	result := make([]string, len(r.securityGroups))
	for i, group := range r.securityGroups {
		result[i] = group.GetId()
	}
	return result
}

func (r *networkAttachmentResolution) hubReferences() []networkingHubReference {
	result := []networkingHubReference{{
		resourceType: "Subnet",
		id:           r.subnet.GetId(),
		hubID:        r.subnet.GetStatus().GetHub(),
	}}
	for _, group := range r.securityGroups {
		result = append(result, networkingHubReference{
			resourceType: "SecurityGroup",
			id:           group.GetId(),
			hubID:        group.GetStatus().GetHub(),
		})
	}
	return result
}

// maxComputeNetworkAttachments is the number of network attachments that a ComputeInstance can have, the primary one
// included.
const maxComputeNetworkAttachments = 8

// resolveComputeNetworkAttachments resolves the network attachment list of a ComputeInstance create and returns it in
// stored order: the primary attachment first, then the secondary ones in request order. The base request holds the
// scope and the DAOs of every attachment. The order of the checks is part of the API, because a request that breaks
// several rules gets the error of the first one:
//
//  1. Each attachment is resolved on its own, with the defaulting rules of the unified networking design.
//  2. Without an attachment on a primary-role VirtualNetwork, the tenant defaults are added as the primary one.
//  3. The list rules.
//  4. The workload gates, on the locked Subnets and SecurityGroups of every attachment.
//
// The caller has locked the Tenant.
func resolveComputeNetworkAttachments(ctx context.Context, logger *slog.Logger, guards *networkingGuards,
	settings NetworkingSettings, base networkAttachmentRequest,
	attachments []*privatev1.ComputeNetworkAttachment) ([]*networkAttachmentResolution, error) {
	var primary, secondary []*networkAttachmentResolution
	for i, attachment := range attachments {
		request := base
		request.subnet = attachment.GetSubnet()
		request.securityGroups = attachment.GetSecurityGroups()
		request.source = fmt.Sprintf("spec.network_attachments[%d]", i)
		resolution, err := resolveNetworkAttachment(ctx, guards, request)
		if err != nil {
			return nil, err
		}
		if hasSecondaryRole(resolution.virtualNetwork) {
			secondary = append(secondary, resolution)
		} else {
			primary = append(primary, resolution)
		}
	}
	if len(primary) == 0 {
		request := base
		request.source = "spec.network_attachments"
		resolution, err := resolveNetworkAttachment(ctx, guards, request)
		if err != nil {
			return nil, err
		}
		primary = append(primary, resolution)
	}
	result := slices.Concat(primary, secondary)
	if err := checkComputeNetworkAttachments(result); err != nil {
		return nil, err
	}
	if err := lockNetworkAttachments(ctx, guards, result); err != nil {
		return nil, err
	}
	for _, resolution := range result {
		if err := checkAttachmentResolution(resolution.request, resolution); err != nil {
			return nil, err
		}
	}
	// Only the primary attachment can come from the tenant defaults: the default VirtualNetwork is primary-role.
	if result[0].usedDefaults {
		if settings.ProvisioningEnabled {
			if err := requireDefaultNetworkingReady(ctx, guards.tenants, base.tenant); err != nil {
				return nil, err
			}
		}
		logger.InfoContext(ctx, "PopulatedNetworkAttachmentsDefaults",
			slog.String("tenant", base.tenant),
			slog.String("subnet_id", result[0].subnet.GetId()),
			slog.Any("security_group_ids", result[0].securityGroupIDs()))
	}
	return result, nil
}

// checkComputeNetworkAttachments applies the list rules of the unified networking design, in its order. It needs no
// locks: the VirtualNetwork and the CIDR of a Subnet and the role of a VirtualNetwork are immutable.
func checkComputeNetworkAttachments(attachments []*networkAttachmentResolution) error {
	primaries := 0
	for _, attachment := range attachments {
		if !hasSecondaryRole(attachment.virtualNetwork) {
			primaries++
		}
	}
	if primaries != 1 {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"exactly one network attachment must use a VirtualNetwork with interface role primary")
	}
	virtualNetworks := make(map[string]bool, len(attachments))
	for _, attachment := range attachments {
		id := attachment.virtualNetwork.GetId()
		if virtualNetworks[id] {
			return grpcstatus.Error(grpccodes.InvalidArgument, "at most one network attachment per VirtualNetwork")
		}
		virtualNetworks[id] = true
	}
	var prefixes []netip.Prefix
	for _, attachment := range attachments {
		prefix, err := netip.ParsePrefix(attachment.subnet.GetSpec().GetIpv4Cidr())
		if err != nil {
			return grpcstatus.Errorf(grpccodes.Internal, "failed to parse the CIDR of Subnet '%s'",
				attachment.subnet.GetId())
		}
		if slices.ContainsFunc(prefixes, prefix.Overlaps) {
			return grpcstatus.Error(grpccodes.InvalidArgument, "network attachments have overlapping Subnet CIDRs")
		}
		prefixes = append(prefixes, prefix)
	}
	if len(attachments) > maxComputeNetworkAttachments {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "at most %d network attachments are supported",
			maxComputeNetworkAttachments)
	}
	return nil
}

// resolveNetworkAttachment resolves one network attachment with the defaulting rules of the unified networking design.
// It takes no locks and checks no gates.
func resolveNetworkAttachment(ctx context.Context, guards *networkingGuards,
	request networkAttachmentRequest) (*networkAttachmentResolution, error) {
	result := &networkAttachmentResolution{request: request}
	if err := resolveAttachmentSubnet(ctx, guards, request, result); err != nil {
		return nil, err
	}
	if err := resolveAttachmentSecurityGroups(ctx, guards, request, result); err != nil {
		return nil, err
	}
	return result, nil
}

// resolveAttachmentSubnet finds the requested Subnet, or the tenant's default, and reads its VirtualNetwork.
func resolveAttachmentSubnet(ctx context.Context, guards *networkingGuards, request networkAttachmentRequest,
	result *networkAttachmentResolution) error {
	var err error
	if request.subnet == nil || refKey(request.subnet) == "" {
		result.subnet, err = findTenantDefault(ctx, guards.subnets, request.tenant,
			func(subnet *privatev1.Subnet) bool { return subnet.GetMetadata().GetName() == defaultSubnetName })
		if err != nil {
			return err
		}
		if result.subnet == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%s.subnet: tenant '%s' has no default Subnet", request.source, request.tenant)
		}
		result.usedDefaults = true
	} else {
		// Resolve the reference in the workload's tenant and project, or fall back to a tenant default,
		// which is tenant-wide. The caller-scoped DAO finds the default because the tenant's default
		// project is always visible for the tenant.
		result.subnet, err = findInScope(ctx, request.subnetsDao, request.tenant, request.project, "Subnet",
			request.subnet.GetId(), request.subnet.GetName())
		if err != nil {
			return err
		}
		if result.subnet == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%s.subnet: Subnet '%s' does not exist", request.source, refKey(request.subnet))
		}
	}
	virtualNetworkID := refKey(result.subnet.GetSpec().GetVirtualNetwork())
	virtualNetworks, err := guards.virtualNetworks.List().
		SetFilter(fmt.Sprintf("this.id == %q", virtualNetworkID)).
		SetLimit(1).
		Do(ctx)
	if err != nil {
		return grpcstatus.Error(grpccodes.Internal, "failed to find the VirtualNetwork of the Subnet")
	}
	if len(virtualNetworks.GetItems()) == 0 {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"%s.subnet: the VirtualNetwork of Subnet '%s' does not exist", request.source, result.subnet.GetId())
	}
	result.virtualNetwork = virtualNetworks.GetItems()[0]
	return nil
}

// resolveAttachmentSecurityGroups finds the requested SecurityGroups, or the tenant's default SecurityGroup when the
// Subnet is in the tenant's default VirtualNetwork.
func resolveAttachmentSecurityGroups(ctx context.Context, guards *networkingGuards, request networkAttachmentRequest,
	result *networkAttachmentResolution) error {
	virtualNetworkID := result.virtualNetwork.GetId()
	if len(request.securityGroups) == 0 {
		if result.virtualNetwork.GetMetadata().GetLabels()[defaultLabel] != "true" {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%s.security_groups: at least one SecurityGroup is required for a Subnet outside the tenant's "+
					"default VirtualNetwork", request.source)
		}
		group, err := findTenantDefault(ctx, guards.securityGroups, request.tenant,
			func(group *privatev1.SecurityGroup) bool {
				return refKey(group.GetSpec().GetVirtualNetwork()) == virtualNetworkID
			})
		if err != nil {
			return err
		}
		if group == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%s.security_groups: tenant '%s' has no default SecurityGroup", request.source, request.tenant)
		}
		result.securityGroups = []*privatev1.SecurityGroup{group}
		result.usedDefaults = true
		return nil
	}
	groups, err := resolveRequestedSecurityGroupsWithLookup(ctx, request, virtualNetworkID, result.subnet.GetId(),
		func(ctx context.Context, tenant string, ids, names []string) ([]*privatev1.SecurityGroup, error) {
			quote := func(values []string) string {
				quoted := make([]string, len(values))
				for i, value := range values {
					quoted[i] = fmt.Sprintf("%q", value)
				}
				return "[" + strings.Join(quoted, ", ") + "]"
			}
			// The DAO clamps this to its configured maximum (normally 1000).
			// Never resolve references from a truncated candidate set.
			rows, err := request.securityGroupsDao.List().
				SetFilter(fmt.Sprintf("this.metadata.tenant == %q && this.metadata.project == %q && "+
					"(this.id in %s || this.metadata.name in %s)",
					tenant, request.project, quote(ids), quote(names))).
				SetLimit(math.MaxInt32).
				Do(ctx)
			if err != nil {
				return nil, err
			}
			if int(rows.GetTotal()) > len(rows.GetItems()) {
				return nil, errSecurityGroupLookupTruncated
			}
			found := rows.GetItems()
			// Tenant defaults are tenant-wide, so a default SecurityGroup of the tenant resolves from any
			// project of the tenant. Resolve only the references the scoped lookup missed, with the same
			// caller-scoped DAO, so project visibility stays enforced.
			// An exact ID wins over a name match, so a local group named with a default's ID never shadows the
			// default: look up by ID every key no row has as its ID, and by name only the keys nothing matched.
			missingIDs, missingNames := missingSecurityGroupKeys(found, ids)
			if len(missingIDs) == 0 {
				return found, nil
			}
			defaults, err := request.securityGroupsDao.List().
				SetFilter(fmt.Sprintf("%s && (this.id in %s || this.metadata.name in %s)",
					tenantDefaultFilter(tenant), quote(missingIDs), quote(missingNames))).
				SetLimit(math.MaxInt32).
				Do(ctx)
			if err != nil {
				return nil, err
			}
			if int(defaults.GetTotal()) > len(defaults.GetItems()) {
				return nil, errSecurityGroupLookupTruncated
			}
			// Deleting defaults stay in the result, so the readiness check reports them as being deleted, as
			// it does for the workload project's groups.
			return append(found, defaults.GetItems()...), nil
		})
	if err != nil {
		return err
	}
	result.securityGroups = groups
	return nil
}

// missingSecurityGroupKeys returns the requested keys that no row has as its ID, and the keys that no row matched by
// ID or name.
func missingSecurityGroupKeys(rows []*privatev1.SecurityGroup, keys []string) (missingIDs, missingNames []string) {
	ids := make(map[string]struct{}, len(rows))
	names := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		ids[row.GetId()] = struct{}{}
		names[row.GetMetadata().GetName()] = struct{}{}
	}
	for _, key := range keys {
		if _, ok := ids[key]; ok {
			continue
		}
		missingIDs = append(missingIDs, key)
		if _, ok := names[key]; !ok {
			missingNames = append(missingNames, key)
		}
	}
	return missingIDs, missingNames
}

// securityGroupBatchLookup finds only the requested IDs and names in the tenant. The production callback also
// preserves the request's project and caller-scoped DAO visibility.
type securityGroupBatchLookup func(context.Context, string, []string, []string) ([]*privatev1.SecurityGroup, error)

var errSecurityGroupLookupTruncated = errors.New("matching SecurityGroups exceed the DAO query limit")

// resolveRequestedSecurityGroupsWithLookup resolves explicit references with one lookup, in request order. Defaults
// remain in resolveAttachmentSecurityGroups, and row locking follows complete reference validation.
func resolveRequestedSecurityGroupsWithLookup(ctx context.Context, request networkAttachmentRequest,
	virtualNetworkID, subnetID string, lookup securityGroupBatchLookup) ([]*privatev1.SecurityGroup, error) {
	keys := make([]string, 0, len(request.securityGroups))
	seenKeys := map[string]bool{}
	for _, ref := range request.securityGroups {
		key := refKey(ref)
		if !seenKeys[key] {
			keys = append(keys, key)
			seenKeys[key] = true
		}
	}
	// Every local reference retains its existing ID-first, then name fallback.
	rows, err := lookup(ctx, request.tenant, keys, keys)
	if err != nil {
		if errors.Is(err, errSecurityGroupLookupTruncated) {
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to resolve the network references: %s", err)
		}
		return nil, grpcstatus.Error(grpccodes.Internal, "failed to resolve the network references")
	}
	byID := make(map[string]*privatev1.SecurityGroup, len(rows))
	byName := make(map[string][]*privatev1.SecurityGroup)
	for _, group := range rows {
		byID[group.GetId()] = group
		name := group.GetMetadata().GetName()
		byName[name] = append(byName[name], group)
	}
	groups := make([]*privatev1.SecurityGroup, 0, len(request.securityGroups))
	seen := map[string]bool{}
	for i, ref := range request.securityGroups {
		key := refKey(ref)
		group := byID[key]
		if group == nil {
			matches := byName[key]
			if len(matches) > 1 {
				return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
					"name '%s' matches %d records; use the ID", key, len(matches))
			}
			if len(matches) == 1 {
				group = matches[0]
			}
		}
		if group == nil {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%s.security_groups[%d]: SecurityGroup '%s' does not exist", request.source, i, key)
		}
		if seen[group.GetId()] {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%s.security_groups[%d]: SecurityGroup '%s' is listed twice", request.source, i, group.GetId())
		}
		seen[group.GetId()] = true
		if refKey(group.GetSpec().GetVirtualNetwork()) != virtualNetworkID {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
				"%s.security_groups[%d]: SecurityGroup '%s' belongs to another VirtualNetwork than Subnet '%s'",
				request.source, i, group.GetId(), subnetID)
		}
		groups = append(groups, group)
	}
	return groups, nil
}

// lockNetworkAttachments locks the Subnets of all the attachments, then their SecurityGroups, each kind in ID order, and
// replaces them with the locked rows.
func lockNetworkAttachments(ctx context.Context, guards *networkingGuards,
	attachments []*networkAttachmentResolution) error {
	var subnetIDs, groupIDs []string
	for _, attachment := range attachments {
		subnetIDs = append(subnetIDs, attachment.subnet.GetId())
		groupIDs = append(groupIDs, attachment.securityGroupIDs()...)
	}
	subnets, err := lockRecords(ctx, guards.subnets, subnetIDs)
	if err != nil {
		return err
	}
	groups, err := lockRecords(ctx, guards.securityGroups, groupIDs)
	if err != nil {
		return err
	}
	for _, attachment := range attachments {
		attachment.subnet = subnets[attachment.subnet.GetId()]
		for i, group := range attachment.securityGroups {
			attachment.securityGroups[i] = groups[group.GetId()]
		}
	}
	return nil
}

// checkAttachmentResolution checks the locked Subnet and SecurityGroups: READY, not being deleted, in the Subnet's
// VirtualNetwork, and an automatic SecurityGroup only for the workers of its Cluster.
func checkAttachmentResolution(request networkAttachmentRequest, result *networkAttachmentResolution) error {
	if err := validateResolvedSubnetReady(result.subnet, result.subnet.GetId(), " in "+request.source); err != nil {
		return err
	}
	for _, group := range result.securityGroups {
		if err := validateResolvedSecurityGroup(group, group.GetId(), " in "+request.source,
			result.virtualNetwork.GetId()); err != nil {
			return err
		}
		if isAutomatic(group.GetMetadata()) &&
			(request.automaticGroupOwner == "" ||
				group.GetMetadata().GetLabels()[autoCreatedForLabel] != request.automaticGroupOwner) {
			return grpcstatus.Errorf(grpccodes.FailedPrecondition,
				"%s.security_groups: SecurityGroup '%s' is automatic; only the workers of its Cluster use it",
				request.source, group.GetId())
		}
	}
	return nil
}

const (
	// tenantDefaultNetworkingNotReadyPrefix is the stable prefix of the errors returned when a workload create is gated
	// on a tenant's default networking readiness. A tenant that doesn't exist is reported separately, without this
	// prefix. Keep it stable: clients and tests match it.
	tenantDefaultNetworkingNotReadyPrefix = "tenant default networking is not ready"

	// tenantDefaultNetworkingDeleting is the message while the tenant, and with it its default networking, is
	// being deleted.
	tenantDefaultNetworkingDeleting = "the tenant is being deleted; retry after the tenant is recreated"

	// tenantDefaultNetworkingRetryGuidance is the next step when the readiness reason doesn't need an administrator.
	tenantDefaultNetworkingRetryGuidance = "Retry shortly; if the problem persists, contact your cloud provider " +
		"administrator."

	// tenantDefaultNetworkingPendingGuidance is the next step when the readiness detail lists pending prerequisites.
	// A missing prerequisite can be a configuration gap, so it doesn't promise that retrying alone will help.
	tenantDefaultNetworkingPendingGuidance = "Retry when the listed prerequisites are ready. If you don't know " +
		"whether they're configured, contact your cloud provider administrator to check."
)

// requireDefaultNetworkingReady checks that the tenant's DefaultNetworkingReady condition is True.
func requireDefaultNetworkingReady(ctx context.Context, tenants *dao.GenericDAO[*privatev1.Tenant], tenant string) error {
	response, err := tenants.List().SetFilter(fmt.Sprintf("this.id == %q", tenant)).SetLimit(1).Do(ctx)
	if err != nil {
		return grpcstatus.Error(grpccodes.Internal, "failed to check the tenant default networking")
	}
	items := response.GetItems()
	if len(items) == 0 {
		return tenantNotFoundError(tenant)
	}
	if condition := tenantCondition(items[0],
		privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY); condition != nil &&
		condition.GetStatus() == privatev1.ConditionStatus_CONDITION_STATUS_TRUE {
		return nil
	}
	return tenantDefaultNetworkingError(items[0])
}

// tenantDefaultNetworkingError explains why a tenant's default networking isn't ready, using the readiness
// condition the tenant controller already maintains. The message names the unmet prerequisite and the tenant
// resource that is missing, and tells the user whether to wait or contact an administrator. It contains only the
// tenant's own resources and platform-level readiness state, so it is safe to return to the tenant.
func tenantDefaultNetworkingError(tenant *privatev1.Tenant) error {
	condition := tenantCondition(tenant, privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY)
	reason := ""
	if condition != nil {
		reason = strings.TrimSpace(condition.GetReason())
	}
	if tenant.GetMetadata().HasDeletionTimestamp() || reason == "Deleting" {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"%s: %s", tenantDefaultNetworkingNotReadyPrefix, tenantDefaultNetworkingDeleting)
	}
	if condition == nil {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"%s: the tenant has not reported default networking readiness yet. %s",
			tenantDefaultNetworkingNotReadyPrefix, tenantDefaultNetworkingRetryGuidance)
	}
	detail := strings.TrimSuffix(strings.TrimSpace(condition.GetMessage()), ".")
	fromMessage := detail != ""
	if detail == "" {
		detail = reason
	}
	guidance := tenantDefaultNetworkingGuidance(reason, fromMessage)
	if detail == "" {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition,
			"%s: %s", tenantDefaultNetworkingNotReadyPrefix, guidance)
	}
	return grpcstatus.Errorf(grpccodes.FailedPrecondition,
		"%s: %s. %s", tenantDefaultNetworkingNotReadyPrefix, detail, guidance)
}

// tenantDefaultNetworkingGuidance returns the next step for a default networking readiness condition reason. The
// pending guidance applies only when the condition message lists the pending prerequisites.
func tenantDefaultNetworkingGuidance(reason string, hasDetail bool) string {
	if reason == "ResourceFailed" {
		return "Contact your cloud provider administrator to repair the default networking resources or add " +
			"external IP capacity."
	}
	if reason == "ResourcesPending" && hasDetail {
		return tenantDefaultNetworkingPendingGuidance
	}
	return tenantDefaultNetworkingRetryGuidance
}

// tenantCondition returns the tenant's condition of the given type, or nil.
func tenantCondition(tenant *privatev1.Tenant,
	conditionType privatev1.TenantConditionType) *privatev1.TenantCondition {
	for _, condition := range tenant.GetStatus().GetConditions() {
		if condition.GetType() == conditionType {
			return condition
		}
	}
	return nil
}

// tenantDefaultFilter selects the system-managed defaults of a tenant's default project.
func tenantDefaultFilter(tenant string) string {
	return fmt.Sprintf(`this.metadata.tenant == %q && this.metadata.project == "" && `+
		`this.metadata.labels["%s"] == "true"`, tenant, defaultLabel)
}

// findTenantDefault returns the tenant's one default-labeled record of a kind that the match function accepts, or nil.
func findTenantDefault[O lifecycleResource](ctx context.Context, objectDao *dao.GenericDAO[O], tenant string,
	match func(O) bool) (O, error) {
	var zero O
	response, err := objectDao.List().
		SetFilter(tenantDefaultFilter(tenant)).
		Do(ctx)
	if err != nil {
		return zero, grpcstatus.Error(grpccodes.Internal, "failed to find the tenant defaults")
	}
	for _, item := range response.GetItems() {
		if match(item) {
			return item, nil
		}
	}
	return zero, nil
}

// findInScope finds a record of the tenant and project, or a tenant default of the tenant's default project, by ID
// and optional name. It returns nil when there is none, also when the record belongs to another tenant or project or
// the DAO doesn't let the caller see it.
func findInScope[O referenceResource](ctx context.Context, objectDao *dao.GenericDAO[O], tenant, project, kind,
	id, name string) (O, error) {
	scope := referenceScope{tenant: tenant, project: project}
	object, err := resolveResourceInScope(ctx, objectDao, scope, id, name, kind, "",
		grpccodes.NotFound)
	if err == nil || grpcstatus.Code(err) != grpccodes.NotFound {
		return object, err
	}
	// An exact tenant default ID wins over a name match, so a local resource named with a default's ID never
	// shadows the default.
	if id != "" {
		object, err = findTenantDefault(ctx, objectDao, tenant, func(item O) bool {
			return item.GetId() == id && (name == "" || item.GetMetadata().GetName() == name)
		})
		if err != nil || object.GetId() != "" {
			return object, err
		}
	}
	// A local reference may carry a name in its ID field; keep resolving that form by name.
	if id != "" && name == "" {
		object, err = resolveResourceInScope(ctx, objectDao, scope, "", id, kind, "",
			grpccodes.NotFound)
		if err == nil || grpcstatus.Code(err) != grpccodes.NotFound {
			return object, err
		}
	}
	return findTenantDefaultInScope(ctx, objectDao, tenant, id, name)
}

// findTenantDefaultInScope returns the tenant default that the reference identifies, or nil. Tenant defaults are
// tenant-wide but live in the tenant's default project, so they resolve from any project of the tenant.
func findTenantDefaultInScope[O referenceResource](ctx context.Context, objectDao *dao.GenericDAO[O], tenant string,
	id, name string) (O, error) {
	var zero O
	object, err := findTenantDefault(ctx, objectDao, tenant, func(item O) bool {
		if id != "" && name != "" {
			return item.GetId() == id && item.GetMetadata().GetName() == name
		}
		key := referenceIdentifier(id, name)
		return item.GetId() == key || item.GetMetadata().GetName() == key
	})
	if err != nil || object.GetId() == "" {
		return zero, err
	}
	return object, nil
}

// lockRecord locks a record found by a guard DAO.
func lockRecord[O lifecycleResource](ctx context.Context, objectDao *dao.GenericDAO[O], id string) (O, error) {
	var zero O
	response, err := objectDao.Get().SetId(id).SetLock(true).Do(ctx)
	if err != nil {
		return zero, translateLifecycleError(err)
	}
	return response.GetObject(), nil
}

// lockRecords locks the records of one kind found by a guard DAO, in ID order, and returns them by ID. It fails when one
// of them doesn't exist.
func lockRecords[O lifecycleResource](ctx context.Context, objectDao *dao.GenericDAO[O],
	ids []string) (map[string]O, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	response, err := objectDao.Lock().AddIds(ids...).SetReturnObjects(true).Do(ctx)
	if err != nil {
		return nil, translateLifecycleError(err)
	}
	result := make(map[string]O, len(ids))
	for _, object := range response.GetObjects() {
		result[object.GetId()] = object
	}
	return result, nil
}

func lockRecordIfPresent[O lifecycleResource](ctx context.Context, objectDao *dao.GenericDAO[O], id string) (O, bool, error) {
	var zero O
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return zero, false, err
	}
	var object O
	notFound := false
	err = tx.Savepoint(ctx, func(savepointCtx context.Context) error {
		object, err = lockRecord(savepointCtx, objectDao, id)
		if err != nil {
			notFound = grpcstatus.Code(err) == grpccodes.NotFound
			return err
		}
		return nil
	})
	if err != nil {
		if notFound {
			return zero, false, nil
		}
		return zero, false, err
	}
	return object, true, nil
}
