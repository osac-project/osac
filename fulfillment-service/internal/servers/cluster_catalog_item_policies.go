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

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// validateAndCanonicalizeClusterCatalogItemPolicies checks the locked values and editable defaults
// of the Cluster Catalog Item being saved. It resolves version, secret, network, and worker instance type
// references using each field's full or local reference rules, then stores target IDs and names
// in the policy. The request transaction holds dependency locks until the save ends.
// On error, the caller discards this copy of the item; Template parameters are checked separately.
func validateAndCanonicalizeClusterCatalogItemPolicies(
	ctx context.Context,
	item *privatev1.ClusterCatalogItem,
	currentSSHKeyPolicy *privatev1.FullSecretReferenceFieldPolicy,
	tenancyLogic auth.TenancyLogic,
	bareMetalInstanceTypesDao *dao.GenericDAO[*privatev1.BareMetalInstanceType],
	instanceTypesDao *dao.GenericDAO[*privatev1.InstanceType],
	clusterVersionsDao *dao.GenericDAO[*privatev1.ClusterVersion],
	secretsDao *dao.GenericDAO[*privatev1.Secret],
	subnetsDao *dao.GenericDAO[*privatev1.Subnet],
	securityGroupsDao *dao.GenericDAO[*privatev1.SecurityGroup],
	addOnOperatorsDao *dao.GenericDAO[*privatev1.AddOnOperator],
) error {
	if item == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "catalog item is mandatory")
	}
	fields := item.GetFields()
	if fields == nil {
		return nil
	}
	scope := catalogItemScope(item)

	if err := validateClusterCatalogItemVersionPolicy(ctx, scope, fields.GetVersion(), clusterVersionsDao); err != nil {
		return err
	}

	if err := validateClusterCatalogItemPullSecretPolicy(ctx, scope, fields.GetPullSecretSecret(), secretsDao); err != nil {
		return err
	}

	if err := validateCatalogItemSSHKeyPolicy(ctx, tenancyLogic, scope, fields.GetSshKey(), currentSSHKeyPolicy, secretsDao); err != nil {
		return err
	}

	if err := validateClusterCatalogItemNetworkCIDRPolicies(fields.GetNetwork()); err != nil {
		return err
	}

	if err := validateClusterCatalogItemScalarPolicies(fields); err != nil {
		return err
	}

	if err := validateClusterCatalogItemNetworkAttachmentPolicy(ctx, scope, fields.GetNetworkAttachment(), subnetsDao, securityGroupsDao); err != nil {
		return err
	}

	if err := validateClusterCatalogItemAddOnOperatorPolicy(ctx, fields.GetAddOnOperators(), addOnOperatorsDao); err != nil {
		return err
	}
	return validateClusterCatalogItemNodeSetPolicy(ctx, item, bareMetalInstanceTypesDao, instanceTypesDao)
}

// applyClusterCatalogItemPolicies merges the offering's field rules into a new Cluster spec.
// It rejects caller values for locked fields, keeps caller values for editable fields, and copies
// locked/default values into omitted fields. Explicit zero, false, and empty strings count as
// supplied; empty collections follow their existing omitted-input behavior. The caller discards
// this spec on error and resolves copied references and Template defaults afterward.
func applyClusterCatalogItemPolicies(spec *privatev1.ClusterSpec, fields *privatev1.ClusterCatalogItemFields) error {
	if spec == nil || fields == nil {
		return nil
	}
	if err := applyPolicy(fields.GetVersion(), spec.GetVersion() != nil, spec.SetVersion, decodeClusterVersionReferencePolicy, cloneMessage[*privatev1.ClusterVersionReference]); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	if err := applyPolicy(fields.GetSshKey(), spec.GetSshKey() != nil, spec.SetSshKey, decodeFullSecretReferencePolicy, cloneMessage[*privatev1.SecretReference]); err != nil {
		return fmt.Errorf("ssh_key: %w", err)
	}
	if err := applyPolicy(fields.GetPullSecretSecret(), spec.GetPullSecretSecret() != nil, spec.SetPullSecretSecret, decodeSecretReferencePolicy, cloneMessage[*privatev1.SecretLocalReference]); err != nil {
		return fmt.Errorf("pull_secret_secret: %w", err)
	}
	if err := applyPolicy(fields.GetAutoExternalIpAttachment(), spec.HasAutoExternalIpAttachment(), spec.SetAutoExternalIpAttachment, decodeBoolPolicy, identity[bool]); err != nil {
		return fmt.Errorf("auto_external_ip_attachment: %w", err)
	}
	if err := applyPolicy(fields.GetNetworkAttachment(), spec.GetNetworkAttachment() != nil, spec.SetNetworkAttachment, decodeClusterNetworkAttachmentPolicy, cloneMessage[*privatev1.ClusterNetworkAttachment]); err != nil {
		return fmt.Errorf("network_attachment: %w", err)
	}
	if err := applyPolicy(fields.GetNodeSets(), len(spec.GetNodeSets()) > 0, spec.SetNodeSets, decodeClusterNodeSetMapPolicy, cloneClusterNodeSets); err != nil {
		return fmt.Errorf("node_sets: %w", err)
	}
	if err := applyPolicy(fields.GetAddOnOperators(), len(spec.GetAddOnOperators()) > 0, func(value *privatev1.AddOnOperatorReferenceList) {
		spec.SetAddOnOperators(value.GetItems())
	}, decodeAddOnOperatorReferenceListPolicy, cloneMessage[*privatev1.AddOnOperatorReferenceList]); err != nil {
		return fmt.Errorf("add_on_operators: %w", err)
	}
	return applyClusterCatalogItemNetworkPolicies(spec, fields.GetNetwork())
}

// validateClusterCatalogItemAddOnOperatorPolicy resolves both governed policy branches against
// the published shared operator catalog and stores canonical references in the detached item.
func validateClusterCatalogItemAddOnOperatorPolicy(
	ctx context.Context,
	policy *privatev1.AddOnOperatorReferenceListFieldPolicy,
	operatorsDao *dao.GenericDAO[*privatev1.AddOnOperator],
) error {
	if policy == nil {
		return nil
	}
	state, err := decodeAddOnOperatorReferenceListPolicy(policy)
	if err != nil {
		return catalogItemPolicyError("fields.add_on_operators", err.Error())
	}
	resolveList := func(list *privatev1.AddOnOperatorReferenceList, field string) error {
		if list == nil {
			return nil
		}
		for index, ref := range list.GetItems() {
			if ref == nil {
				return catalogItemPolicyError(fmt.Sprintf("%s.items[%d]", field, index), "reference must not be null")
			}
			itemField := fmt.Sprintf("%s.items[%d]", field, index)
			if err := validatePlatformReference(ref, "add-on operator", " in "+itemField); err != nil {
				return catalogItemPolicyError(itemField, grpcstatus.Convert(err).Message())
			}
			operator, err := resolveLockedPlatformResource(
				ctx, operatorsDao, ref.GetId(), ref.GetName(),
				"add-on operator", " in "+itemField, grpccodes.InvalidArgument,
			)
			if err != nil {
				status := grpcstatus.Convert(err)
				if status.Code() == grpccodes.InvalidArgument || status.Code() == grpccodes.NotFound {
					return catalogItemPolicyError(itemField, status.Message())
				}
				return err
			}
			if err := validateResourceNotDeleted("add-on operator", refKey(ref), " in "+itemField, operator.GetMetadata()); err != nil {
				return catalogItemPolicyError(itemField, grpcstatus.Convert(err).Message())
			}
			if !operator.GetPublished() {
				return catalogItemPolicyError(itemField,
					fmt.Sprintf("add-on operator %q is not published", operator.GetMetadata().GetName()))
			}
			canonicalizeResourceReference(ref, operator)
		}
		return nil
	}
	if state.hasLocked {
		if err := resolveList(state.lockedValue, "fields.add_on_operators.locked"); err != nil {
			return err
		}
	}
	if state.hasDefault {
		if err := resolveList(state.defaultValue, "fields.add_on_operators.editable.default_value"); err != nil {
			return err
		}
	}
	return nil
}

// applyClusterCatalogItemNetworkPolicies applies pod and service CIDR policies to a detached spec.
// It preserves supplied-field presence and allocates network settings only when assigning a policy value.
func applyClusterCatalogItemNetworkPolicies(spec *privatev1.ClusterSpec, networkPolicies *privatev1.ClusterNetworkFieldPolicies) error {
	network := spec.GetNetwork()
	ensureNetwork := func() *privatev1.ClusterNetwork {
		if spec.GetNetwork() == nil {
			spec.SetNetwork(&privatev1.ClusterNetwork{})
		}
		return spec.GetNetwork()
	}
	if err := applyPolicy(networkPolicies.GetPodCidr(), network != nil && network.HasPodCidr(), func(value string) {
		ensureNetwork().SetPodCidr(value)
	}, decodeStringPolicy, identity[string]); err != nil {
		return fmt.Errorf("pod_cidr: %w", err)
	}
	if err := applyPolicy(networkPolicies.GetServiceCidr(), network != nil && network.HasServiceCidr(), func(value string) {
		ensureNetwork().SetServiceCidr(value)
	}, decodeStringPolicy, identity[string]); err != nil {
		return fmt.Errorf("service_cidr: %w", err)
	}
	return nil
}

// validateClusterCatalogItemVersionPolicy resolves and canonicalizes a locked/default version and checks its lifecycle.
func validateClusterCatalogItemVersionPolicy(
	ctx context.Context,
	scope referenceScope,
	policy *privatev1.ClusterVersionReferenceFieldPolicy,
	clusterVersionsDao *dao.GenericDAO[*privatev1.ClusterVersion],
) error {
	if policy == nil {
		return nil
	}
	state, err := decodeClusterVersionReferencePolicy(policy)
	if err != nil {
		return catalogItemPolicyError("fields.version", err.Error())
	}
	resolve := func(ref *privatev1.ClusterVersionReference) (*privatev1.ClusterVersionReference, error) {
		if ref == nil {
			return nil, nil
		}
		resolved, resolveErr := resolveLockedFullResourceReference(ctx, clusterVersionsDao, scope, ref,
			"cluster version", " in fields.version", grpccodes.InvalidArgument)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if err := validateResolvedClusterVersion(resolved, refKey(ref), " in fields.version"); err != nil {
			return nil, err
		}
		return buildClusterVersionReference(resolved), nil
	}
	if state.hasLocked {
		canonical, resolveErr := resolve(state.lockedValue)
		if resolveErr != nil {
			return resolveErr
		}
		policy.SetLocked(canonical)
	}
	if state.hasDefault {
		canonical, resolveErr := resolve(state.defaultValue)
		if resolveErr != nil {
			return resolveErr
		}
		policy.GetEditable().SetDefaultValue(canonical)
	}
	return nil
}

// validateClusterCatalogItemPullSecretPolicy checks a locked pull secret or editable default
// in the Catalog Item's exact tenant/project, verifies its type, and stores its ID/name.
// A shared offering cannot set a tenant-local secret for every tenant, so it may only leave
// this field editable.
func validateClusterCatalogItemPullSecretPolicy(
	ctx context.Context,
	scope referenceScope,
	policy *privatev1.SecretReferenceFieldPolicy,
	secretsDao *dao.GenericDAO[*privatev1.Secret],
) error {
	if policy == nil {
		return nil
	}
	state, err := decodeSecretReferencePolicy(policy)
	if err != nil {
		return catalogItemPolicyError("fields.pull_secret_secret", err.Error())
	}
	if err := validateSharedCatalogItemLocalReferencePolicy(scope, "fields.pull_secret_secret", state.hasLocked, state.hasDefault); err != nil {
		return err
	}
	resolve := func(ref *privatev1.SecretLocalReference) (*privatev1.SecretLocalReference, error) {
		if ref == nil {
			return nil, nil
		}
		resolved, resolveErr := resolveLockedResourceInScope(ctx, secretsDao, scope, ref.GetId(), ref.GetName(),
			"secret", " in fields.pull_secret_secret", grpccodes.InvalidArgument)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if err := validateResolvedSecretLifecycleAndType(resolved, refKey(ref), "fields.pull_secret_secret",
			privatev1.SecretType_SECRET_TYPE_PULL_SECRET); err != nil {
			return nil, err
		}
		return canonicalSecretLocalReference(resolved), nil
	}
	if state.hasLocked {
		canonical, resolveErr := resolve(state.lockedValue)
		if resolveErr != nil {
			return resolveErr
		}
		policy.SetLocked(canonical)
	}
	if state.hasDefault {
		canonical, resolveErr := resolve(state.defaultValue)
		if resolveErr != nil {
			return resolveErr
		}
		policy.GetEditable().SetDefaultValue(canonical)
	}
	return nil
}

// validateClusterCatalogItemNetworkCIDRPolicies validates and canonicalizes configured pod and service CIDRs.
func validateClusterCatalogItemNetworkCIDRPolicies(network *privatev1.ClusterNetworkFieldPolicies) error {
	if network == nil {
		return nil
	}
	if err := canonicalizeCatalogItemCIDRPolicy(network.GetPodCidr(), "fields.network.pod_cidr"); err != nil {
		return err
	}
	return canonicalizeCatalogItemCIDRPolicy(network.GetServiceCidr(), "fields.network.service_cidr")
}

// validateClusterCatalogItemScalarPolicies checks automatic-external-IP policies without changing them.
func validateClusterCatalogItemScalarPolicies(fields *privatev1.ClusterCatalogItemFields) error {
	if err := validateCatalogItemBoolPolicy(fields.GetAutoExternalIpAttachment(), "fields.auto_external_ip_attachment"); err != nil {
		return err
	}

	return nil
}

// validateClusterCatalogItemNetworkAttachmentPolicy checks the governed subnet and security
// groups in the Catalog Item's exact tenant/project. It stores their IDs and names only after
// readiness and virtual-network compatibility checks pass.
func validateClusterCatalogItemNetworkAttachmentPolicy(
	ctx context.Context,
	scope referenceScope,
	policy *privatev1.ClusterNetworkAttachmentFieldPolicy,
	subnetsDao *dao.GenericDAO[*privatev1.Subnet],
	securityGroupsDao *dao.GenericDAO[*privatev1.SecurityGroup],
) error {
	if policy == nil {
		return nil
	}
	state, err := decodeClusterNetworkAttachmentPolicy(policy)
	if err != nil {
		return catalogItemPolicyError("fields.network_attachment", err.Error())
	}
	if err := validateSharedCatalogItemLocalReferencePolicy(scope, "fields.network_attachment", state.hasLocked, state.hasDefault); err != nil {
		return err
	}
	resolveAttachment := func(attachment *privatev1.ClusterNetworkAttachment) error {
		if attachment == nil || attachment.GetSubnet() == nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'fields.network_attachment.subnet' is required")
		}
		subnetRef := attachment.GetSubnet()
		resolvedSubnet, resolveErr := resolveCatalogItemSubnet(ctx, subnetsDao, scope, subnetRef,
			" in fields.network_attachment.subnet", " in fields.network_attachment.subnet", " in fields.network_attachment")
		if resolveErr != nil {
			return resolveErr
		}
		attachment.SetSubnet(canonicalSubnetLocalReference(resolvedSubnet))
		virtualNetworkID := refKey(resolvedSubnet.GetSpec().GetVirtualNetwork())
		for i, securityGroupRef := range attachment.GetSecurityGroups() {
			if securityGroupRef == nil {
				return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'fields.network_attachment.security_groups[%d]' must not be null", i)
			}
			resolvedSecurityGroup, resolveErr := resolveCatalogItemSecurityGroup(ctx, securityGroupsDao, scope, securityGroupRef,
				fmt.Sprintf(" in fields.network_attachment.security_groups[%d]", i), " in fields.network_attachment", " in fields.network_attachment", virtualNetworkID)
			if resolveErr != nil {
				return resolveErr
			}
			attachment.GetSecurityGroups()[i] = canonicalSecurityGroupLocalReference(resolvedSecurityGroup)
		}
		return nil
	}
	if state.hasLocked {
		if err := resolveAttachment(state.lockedValue); err != nil {
			return err
		}
	}
	if state.hasDefault {
		if err := resolveAttachment(state.defaultValue); err != nil {
			return err
		}
	}
	return nil
}

// validateClusterCatalogItemNodeSetPolicy checks hardware selections in a Catalog Item's
// locked or default NodeSets. A concrete network policy requires each bare-metal type to
// provide a fabric port. Dependency locks are held until the transaction finishes.
func validateClusterCatalogItemNodeSetPolicy(
	ctx context.Context,
	item *privatev1.ClusterCatalogItem,
	bareMetalInstanceTypes *dao.GenericDAO[*privatev1.BareMetalInstanceType],
	instanceTypes *dao.GenericDAO[*privatev1.InstanceType],
) error {
	policy := item.GetFields().GetNodeSets()
	state, err := decodeClusterNodeSetMapPolicy(policy)
	if err != nil {
		return catalogItemPolicyError("fields.node_sets", err.Error())
	}
	networkState, err := decodeClusterNetworkAttachmentPolicy(item.GetFields().GetNetworkAttachment())
	if err != nil {
		return catalogItemPolicyError("fields.network_attachment", err.Error())
	}
	// Defer fabric validation when callers must supply the editable network attachment themselves.
	requiresFabricInterface := networkState.hasLocked || networkState.hasDefault
	var nodeMap *privatev1.ClusterNodeSetMap
	// Only the Catalog Item may supply NodeSets; a caller can supply its own if no policy does.
	switch {
	case state.hasLocked:
		nodeMap = policy.GetLocked()
	case state.hasDefault:
		nodeMap = policy.GetEditable().GetDefaultValue()
	default:
		return nil
	}
	if err := validateClusterNodeSetMap(convertCatalogNodeSets(nodeMap.GetItems())); err != nil {
		return catalogItemPolicyError("fields.node_sets", err.Error())
	}
	for name, node := range nodeMap.GetItems() {
		if node.HasVirtualMachine() {
			field := "fields.node_sets." + name + ".virtual_machine.instance_type"
			ref := node.GetVirtualMachine().GetInstanceType()
			// OSAC-8315: share this lock with VM writes, which may lock networking afterward.
			resolved, err := resolveFullResourceReferenceWithGet(ctx, instanceTypes, catalogItemScope(item), ref,
				"instance type", " in "+field, grpccodes.InvalidArgument, getShareLockedReferenceResource[*privatev1.InstanceType])
			if err != nil {
				return err
			}
			if err := validateResourceNotDeleted("instance type", refKey(ref), " in "+field, resolved.GetMetadata()); err != nil {
				return err
			}
			canonicalizeResourceReference(ref, resolved)
			continue
		}
		field := "fields.node_sets." + name + ".bare_metal.instance_type"
		ref := node.GetBareMetal().GetInstanceType()
		resolved, err := resolveLockedFullResourceReference(ctx, bareMetalInstanceTypes, catalogItemScope(item), ref,
			"bare metal instance type", " in "+field, grpccodes.InvalidArgument)
		if err != nil {
			return err
		}
		if err := validateResourceNotDeleted("bare metal instance type", refKey(ref), " in "+field, resolved.GetMetadata()); err != nil {
			return err
		}
		canonicalizeResourceReference(ref, resolved)
		if requiresFabricInterface {
			if _, err := selectClusterFabricInterface(resolved); err != nil {
				return catalogItemPolicyError("fields.node_sets."+name, err.Error())
			}
		}
	}
	return nil
}

// convertCatalogNodeSets copies catalog-policy values into Cluster NodeSets without aliasing.
func convertCatalogNodeSets(value map[string]*privatev1.ClusterCatalogNodeSet) map[string]*privatev1.ClusterNodeSet {
	if value == nil {
		return nil
	}
	result := make(map[string]*privatev1.ClusterNodeSet, len(value))
	for name, node := range value {
		if node == nil {
			result[name] = nil
			continue
		}
		size := node.GetSize()
		result[name] = privatev1.ClusterNodeSet_builder{
			Size: &size, BareMetal: cloneMessage(node.GetBareMetal()), VirtualMachine: cloneMessage(node.GetVirtualMachine()),
		}.Build()
	}
	return result
}

// decodeSecretReferencePolicy decodes the selected locked/default policy value without mutating the policy.
// An absent policy yields no governed value; malformed behavior returns an error.
// Returned message/list values may alias the policy and must be copied before resource assignment.
func decodeSecretReferencePolicy(policy *privatev1.SecretReferenceFieldPolicy) (policyState[*privatev1.SecretLocalReference], error) {
	if policy == nil {
		return policyState[*privatev1.SecretLocalReference]{}, nil
	}
	if policy.HasLocked() {
		locked := policy.GetLocked()
		if locked == nil {
			return policyState[*privatev1.SecretLocalReference]{}, fmt.Errorf("locked secret policy is empty")
		}
		return policyState[*privatev1.SecretLocalReference]{hasLocked: true, lockedValue: locked}, nil
	}
	if policy.HasEditable() {
		editable := policy.GetEditable()
		if editable == nil {
			return policyState[*privatev1.SecretLocalReference]{}, fmt.Errorf("editable secret policy is empty")
		}
		return policyState[*privatev1.SecretLocalReference]{
			hasDefault:   editable.GetDefaultValue() != nil,
			defaultValue: editable.GetDefaultValue(),
		}, nil
	}
	return policyState[*privatev1.SecretLocalReference]{}, fmt.Errorf("secret policy has no behavior")
}

// decodeClusterVersionReferencePolicy decodes the selected locked/default policy value without mutating the policy.
// An absent policy yields no governed value; malformed behavior returns an error.
// Returned message/list values may alias the policy and must be copied before resource assignment.
func decodeClusterVersionReferencePolicy(
	policy *privatev1.ClusterVersionReferenceFieldPolicy,
) (policyState[*privatev1.ClusterVersionReference], error) {
	if policy == nil {
		return policyState[*privatev1.ClusterVersionReference]{}, nil
	}
	if policy.HasLocked() {
		locked := policy.GetLocked()
		if locked == nil {
			return policyState[*privatev1.ClusterVersionReference]{}, fmt.Errorf("locked cluster version policy is empty")
		}
		return policyState[*privatev1.ClusterVersionReference]{hasLocked: true, lockedValue: locked}, nil
	}
	if policy.HasEditable() {
		editable := policy.GetEditable()
		if editable == nil {
			return policyState[*privatev1.ClusterVersionReference]{}, fmt.Errorf("editable cluster version policy is empty")
		}
		return policyState[*privatev1.ClusterVersionReference]{
			hasDefault:   editable.GetDefaultValue() != nil,
			defaultValue: editable.GetDefaultValue(),
		}, nil
	}
	return policyState[*privatev1.ClusterVersionReference]{}, fmt.Errorf("cluster version policy has no behavior")
}

// decodeClusterNetworkAttachmentPolicy decodes the selected locked/default policy value without mutating the policy.
// An absent policy yields no governed value; malformed behavior returns an error.
// Returned message/list values may alias the policy and must be copied before resource assignment.
func decodeClusterNetworkAttachmentPolicy(
	policy *privatev1.ClusterNetworkAttachmentFieldPolicy,
) (policyState[*privatev1.ClusterNetworkAttachment], error) {
	if policy == nil {
		return policyState[*privatev1.ClusterNetworkAttachment]{}, nil
	}
	if policy.HasLocked() {
		locked := policy.GetLocked()
		if locked == nil {
			return policyState[*privatev1.ClusterNetworkAttachment]{}, fmt.Errorf("locked cluster network attachment policy is empty")
		}
		return policyState[*privatev1.ClusterNetworkAttachment]{hasLocked: true, lockedValue: locked}, nil
	}
	if policy.HasEditable() {
		editable := policy.GetEditable()
		if editable == nil {
			return policyState[*privatev1.ClusterNetworkAttachment]{}, fmt.Errorf("editable cluster network attachment policy is empty")
		}
		return policyState[*privatev1.ClusterNetworkAttachment]{
			hasDefault:   editable.GetDefaultValue() != nil,
			defaultValue: editable.GetDefaultValue(),
		}, nil
	}
	return policyState[*privatev1.ClusterNetworkAttachment]{}, fmt.Errorf("cluster network attachment policy has no behavior")
}

// decodeClusterNodeSetMapPolicy decodes the selected locked/default policy value without mutating the policy.
// An absent policy yields no governed value; malformed behavior returns an error.
// Node sets are converted to resource values with copied BareMetalInstanceType references and explicit sizes.
func decodeClusterNodeSetMapPolicy(policy *privatev1.ClusterNodeSetMapPolicy) (policyState[map[string]*privatev1.ClusterNodeSet], error) {
	if policy == nil {
		return policyState[map[string]*privatev1.ClusterNodeSet]{}, nil
	}
	if policy.HasLocked() {
		locked := policy.GetLocked()
		if locked == nil {
			return policyState[map[string]*privatev1.ClusterNodeSet]{}, fmt.Errorf("locked node sets policy is empty")
		}
		return policyState[map[string]*privatev1.ClusterNodeSet]{hasLocked: true, lockedValue: convertCatalogNodeSets(locked.GetItems())}, nil
	}
	if policy.HasEditable() {
		editable := policy.GetEditable()
		if editable == nil {
			return policyState[map[string]*privatev1.ClusterNodeSet]{}, fmt.Errorf("editable node sets policy is empty")
		}
		defaultValue := editable.GetDefaultValue()
		if defaultValue == nil {
			return policyState[map[string]*privatev1.ClusterNodeSet]{}, nil
		}
		return policyState[map[string]*privatev1.ClusterNodeSet]{hasDefault: true, defaultValue: convertCatalogNodeSets(defaultValue.GetItems())}, nil
	}
	return policyState[map[string]*privatev1.ClusterNodeSet]{}, fmt.Errorf("node sets policy has no behavior")
}

// cloneClusterNodeSets copies the collection and its protobuf values, retaining nil entries.
// The result can be modified without changing the source policy.
func cloneClusterNodeSets(value map[string]*privatev1.ClusterNodeSet) map[string]*privatev1.ClusterNodeSet {
	if value == nil {
		return nil
	}
	result := make(map[string]*privatev1.ClusterNodeSet, len(value))
	for name, nodeSet := range value {
		if nodeSet != nil {
			result[name] = cloneMessage(nodeSet)
		} else {
			result[name] = nil
		}
	}
	return result
}
