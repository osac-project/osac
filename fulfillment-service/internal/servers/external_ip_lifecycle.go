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
	"slices"
	"sort"
	"strconv"
	"strings"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	systemCreator            = "system"
	autoCreatedLabel         = "osac.openshift.io/auto-created"
	autoCreatedForLabel      = "osac.openshift.io/auto-created-for"
	autoCreatedKindLabel     = "osac.openshift.io/auto-created-kind"
	autoCreatedEndpointLabel = "osac.openshift.io/auto-created-endpoint"
	tenantAnnotation         = "osac.openshift.io/tenant"
	autoProvisionedLabel     = "osac.openshift.io/auto-provisioned"
	autoProvisionedForLabel  = "osac.openshift.io/auto-provisioned-for"
)

var validExternalIPAttachmentTransitions = map[privatev1.ExternalIPAttachmentState][]privatev1.ExternalIPAttachmentState{
	privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING: {
		privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY,
		privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED,
		privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING,
	},
	privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY: {
		privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED,
		privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING,
	},
	privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_FAILED: {
		privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_PENDING,
		privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING,
	},
	// DELETING is sticky: no transition leaves it. A failed delete attempt is reported in status.message.
	privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING: {},
}

type externalIPLifecycle struct {
	externalIPDao           *dao.GenericDAO[*privatev1.ExternalIP]
	externalIPAttachmentDao *dao.GenericDAO[*privatev1.ExternalIPAttachment]
	natGatewayDao           *dao.GenericDAO[*privatev1.NATGateway]
	externalIPPoolDao       *dao.GenericDAO[*privatev1.ExternalIPPool]
	computeInstanceDao      *dao.GenericDAO[*privatev1.ComputeInstance]
	clusterDao              *dao.GenericDAO[*privatev1.Cluster]
	bareMetalInstanceDao    *dao.GenericDAO[*privatev1.BareMetalInstance]
	virtualNetworkDao       *dao.GenericDAO[*privatev1.VirtualNetwork]
}

func newExternalIPLifecycle(
	externalIPDao *dao.GenericDAO[*privatev1.ExternalIP],
	externalIPAttachmentDao *dao.GenericDAO[*privatev1.ExternalIPAttachment],
	natGatewayDao *dao.GenericDAO[*privatev1.NATGateway],
	externalIPPoolDao *dao.GenericDAO[*privatev1.ExternalIPPool],
	computeInstanceDao *dao.GenericDAO[*privatev1.ComputeInstance],
	clusterDao *dao.GenericDAO[*privatev1.Cluster],
	bareMetalInstanceDao *dao.GenericDAO[*privatev1.BareMetalInstance],
	virtualNetworkDao *dao.GenericDAO[*privatev1.VirtualNetwork],
) *externalIPLifecycle {
	return &externalIPLifecycle{
		externalIPDao:           externalIPDao,
		externalIPAttachmentDao: externalIPAttachmentDao,
		natGatewayDao:           natGatewayDao,
		externalIPPoolDao:       externalIPPoolDao,
		computeInstanceDao:      computeInstanceDao,
		clusterDao:              clusterDao,
		bareMetalInstanceDao:    bareMetalInstanceDao,
		virtualNetworkDao:       virtualNetworkDao,
	}
}

func validatePrivateLifecycleUpdateMask(mask *fieldmaskpb.FieldMask, allowedStatusPaths, rejectedStatusPaths []string) error {
	if mask == nil || len(mask.GetPaths()) == 0 {
		return grpcstatus.Error(grpccodes.InvalidArgument, "update_mask is mandatory for private lifecycle updates")
	}
	for _, path := range mask.GetPaths() {
		if path == "metadata" || path == "spec" || strings.HasPrefix(path, "metadata"+".") || strings.HasPrefix(path, "spec"+".") {
			continue
		}
		if path == "status" || strings.HasPrefix(path, "status"+".") {
			if slices.Contains(rejectedStatusPaths, path) || !slices.Contains(allowedStatusPaths, path) {
				return grpcstatus.Error(grpccodes.InvalidArgument, "status output field cannot be updated through this path")
			}
			continue
		}
		return grpcstatus.Error(grpccodes.InvalidArgument, "update_mask path is not allowed for this private lifecycle update")
	}
	return nil
}

func rejectOutputStatusOnCreate(hasStatus bool) error {
	if hasStatus {
		return grpcstatus.Error(grpccodes.InvalidArgument, "status output fields cannot be set on create")
	}
	return nil
}

func translateLifecycleError(err error) error {
	if _, ok := errors.AsType[*dao.ErrNotFound](err); ok {
		return grpcstatus.Errorf(grpccodes.NotFound, "object not found")
	}
	if _, ok := errors.AsType[*dao.ErrDeadlock](err); ok {
		return grpcstatus.Errorf(grpccodes.Aborted, "concurrent modification detected, please retry")
	}
	if inUseErr, ok := errors.AsType[*dao.ErrInUse](err); ok {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition, "%s", inUseErr.Error())
	}
	return err
}

func (l *externalIPLifecycle) lockAttachment(ctx context.Context, id string) (
	*privatev1.ExternalIP,
	*privatev1.ExternalIPAttachment,
	*privatev1.Metadata,
	error,
) {
	initialResponse, err := l.externalIPAttachmentDao.Get().SetId(id).Do(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	initial := initialResponse.GetObject()
	externalIPID := refKey(initial.GetSpec().GetExternalIp())
	if externalIPID == "" {
		return nil, nil, nil, errors.New("external IP attachment has no external IP reference")
	}
	targetKind, targetID := externalIPAttachmentTarget(initial)
	if targetID == "" {
		return nil, nil, nil, errors.New("external IP attachment has no target reference")
	}

	// Lock the target first. Workload deletion takes this lock before it cleans up
	// auto-created attachments and ExternalIPs, so this order serializes lifecycle
	// updates/deletes with workload deletion without an EIP -> attachment -> target
	// versus target -> EIP -> attachment deadlock.
	targetMetadata, err := l.lockAttachmentTarget(ctx, initial)
	if err != nil {
		return nil, nil, nil, err
	}

	parentResponse, err := l.externalIPDao.Get().SetId(externalIPID).SetLock(true).Do(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	attachmentResponse, err := l.externalIPAttachmentDao.Get().SetId(id).SetLock(true).Do(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	attachment := attachmentResponse.GetObject()
	if refKey(attachment.GetSpec().GetExternalIp()) != externalIPID {
		return nil, nil, nil, errors.New("external IP attachment reference changed while acquiring lifecycle lock")
	}
	lockedTargetKind, lockedTargetID := externalIPAttachmentTarget(attachment)
	if lockedTargetKind != targetKind || lockedTargetID != targetID {
		return nil, nil, nil, errors.New("external IP attachment target changed while acquiring lifecycle lock")
	}
	return parentResponse.GetObject(), attachment, targetMetadata, nil
}

func externalIPAttachmentTarget(attachment *privatev1.ExternalIPAttachment) (kind, id string) {
	spec := attachment.GetSpec()
	switch {
	case spec.HasComputeInstance():
		return "ComputeInstance", refKey(spec.GetComputeInstance())
	case spec.HasCluster():
		return "Cluster", refKey(spec.GetCluster())
	case spec.HasBaremetalInstance():
		return "BareMetalInstance", refKey(spec.GetBaremetalInstance())
	default:
		return "", ""
	}
}

func (l *externalIPLifecycle) lockAttachmentTarget(
	ctx context.Context,
	attachment *privatev1.ExternalIPAttachment,
) (*privatev1.Metadata, error) {
	kind, id := externalIPAttachmentTarget(attachment)
	switch kind {
	case "ComputeInstance":
		if l.computeInstanceDao == nil {
			return nil, errors.New("compute instance DAO is not configured")
		}
		response, err := l.computeInstanceDao.Get().SetId(id).SetLock(true).Do(ctx)
		if err != nil {
			return nil, err
		}
		return response.GetObject().GetMetadata(), nil
	case "Cluster":
		if l.clusterDao == nil {
			return nil, errors.New("cluster DAO is not configured")
		}
		response, err := l.clusterDao.Get().SetId(id).SetLock(true).Do(ctx)
		if err != nil {
			return nil, err
		}
		return response.GetObject().GetMetadata(), nil
	case "BareMetalInstance":
		if l.bareMetalInstanceDao == nil {
			return nil, errors.New("bare metal instance DAO is not configured")
		}
		response, err := l.bareMetalInstanceDao.Get().SetId(id).SetLock(true).Do(ctx)
		if err != nil {
			return nil, err
		}
		return response.GetObject().GetMetadata(), nil
	default:
		return nil, errors.New("external IP attachment has no target reference")
	}
}

func (l *externalIPLifecycle) lockNATGateway(ctx context.Context, id string) (*privatev1.ExternalIP, *privatev1.NATGateway, error) {
	initialResponse, err := l.natGatewayDao.Get().SetId(id).Do(ctx)
	if err != nil {
		return nil, nil, err
	}
	initial := initialResponse.GetObject()
	externalIPID := refKey(initial.GetSpec().GetExternalIp())
	virtualNetworkID := refKey(initial.GetSpec().GetVirtualNetwork())
	if externalIPID == "" || virtualNetworkID == "" {
		return nil, nil, errors.New("NAT gateway has an incomplete reference")
	}

	parentResponse, err := l.externalIPDao.Get().SetId(externalIPID).SetLock(true).Do(ctx)
	if err != nil {
		return nil, nil, err
	}
	natResponse, err := l.natGatewayDao.Get().SetId(id).SetLock(true).Do(ctx)
	if err != nil {
		return nil, nil, err
	}
	natGateway := natResponse.GetObject()
	if refKey(natGateway.GetSpec().GetExternalIp()) != externalIPID || refKey(natGateway.GetSpec().GetVirtualNetwork()) != virtualNetworkID {
		return nil, nil, errors.New("NAT gateway reference changed while acquiring lifecycle lock")
	}
	if l.virtualNetworkDao == nil {
		return nil, nil, errors.New("virtual network DAO is not configured")
	}
	if _, err = l.virtualNetworkDao.Get().SetId(virtualNetworkID).SetLock(true).Do(ctx); err != nil {
		return nil, nil, err
	}
	return parentResponse.GetObject(), natGateway, nil
}

func (l *externalIPLifecycle) lockExternalIPConsumers(ctx context.Context, externalIP *privatev1.ExternalIP) error {
	if l.externalIPAttachmentDao != nil {
		attachments, err := l.externalIPAttachments(ctx, externalIP)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(attachments))
		for _, attachment := range attachments {
			ids = append(ids, attachment.GetId())
		}
		sort.Strings(ids)
		if len(ids) > 0 {
			if _, err = l.externalIPAttachmentDao.Lock().AddIds(ids...).Do(ctx); err != nil {
				return err
			}
			for _, before := range attachments {
				after, getErr := l.externalIPAttachmentDao.Get().SetId(before.GetId()).Do(ctx)
				if getErr != nil {
					return getErr
				}
				if !sameExternalIPConsumer(before.GetSpec().GetExternalIp(), before.GetMetadata(), after.GetObject().GetSpec().GetExternalIp(), after.GetObject().GetMetadata()) {
					return grpcstatus.Error(grpccodes.Aborted, "ExternalIP consumer identity changed while acquiring lock")
				}
			}
		}
	}
	if l.natGatewayDao != nil {
		gateways, err := l.externalIPNATGateways(ctx, externalIP)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(gateways))
		for _, gateway := range gateways {
			ids = append(ids, gateway.GetId())
		}
		sort.Strings(ids)
		if len(ids) > 0 {
			if _, err = l.natGatewayDao.Lock().AddIds(ids...).Do(ctx); err != nil {
				return err
			}
			for _, before := range gateways {
				after, getErr := l.natGatewayDao.Get().SetId(before.GetId()).Do(ctx)
				if getErr != nil {
					return getErr
				}
				if !sameExternalIPConsumer(before.GetSpec().GetExternalIp(), before.GetMetadata(), after.GetObject().GetSpec().GetExternalIp(), after.GetObject().GetMetadata()) {
					return grpcstatus.Error(grpccodes.Aborted, "ExternalIP consumer identity changed while acquiring lock")
				}
			}
		}
	}
	return nil
}

func (l *externalIPLifecycle) ensureExternalIPAvailable(ctx context.Context, externalIPID, externalIPName string) error {
	return l.ensureExternalIPAvailableExcept(ctx, externalIPID, externalIPName, "")
}

func (l *externalIPLifecycle) ensureExternalIPAvailableExcept(
	ctx context.Context,
	externalIPID string,
	externalIPName string,
	exceptAttachmentID string,
) error {
	parent, err := l.externalIPDao.Get().SetId(externalIPID).Do(ctx)
	if err != nil {
		return err
	}
	if l.externalIPAttachmentDao != nil {
		attachments, err := l.externalIPAttachments(ctx, parent.GetObject())
		if err != nil {
			return err
		}
		for _, attachment := range attachments {
			if attachment.GetId() != exceptAttachmentID {
				return grpcstatus.Errorf(grpccodes.FailedPrecondition,
					"ExternalIP '%s' is already in use by an ExternalIPAttachment", externalIPID)
			}
		}
	}
	if l.natGatewayDao != nil {
		gateways, err := l.externalIPNATGateways(ctx, parent.GetObject())
		if err != nil {
			return err
		}
		if len(gateways) > 0 {
			return grpcstatus.Errorf(grpccodes.FailedPrecondition, "ExternalIP '%s' is already in use by a NATGateway", externalIPID)
		}
	}
	return nil
}

func externalIPConsumerFilter(externalIPID, externalIPName string, owner *privatev1.Metadata) (string, error) {
	if externalIPID == "" {
		return "", grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP parent has no canonical identity")
	}
	if owner.GetTenant() == "" {
		return "", grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP legacy consumer has no name or owner")
	}
	for _, value := range []string{owner.GetTenant(), owner.GetProject()} {
		if err := externalIPLookupValue(value); err != nil {
			return "", err
		}
	}
	keys := []string{externalIPID}
	if externalIPName != "" && externalIPName != externalIPID {
		keys = append(keys, externalIPName)
	}
	conditions := make([]string, 0, len(keys)*2)
	for _, key := range keys {
		if err := externalIPLookupValue(key); err != nil {
			return "", err
		}
		quotedKey := strconv.Quote(key)
		conditions = append(conditions,
			"this.spec.external_ip.id == "+quotedKey,
			"this.spec.external_ip.name == "+quotedKey)
	}
	conditions = append(conditions, `((!has(this.spec.external_ip.id) || this.spec.external_ip.id == "") && (!has(this.spec.external_ip.name) || this.spec.external_ip.name == ""))`)
	// Canonical references remain global blockers. Scope legacy and malformed
	// candidates before the cap so unrelated owners cannot exhaust it.
	return fmt.Sprintf("(this.spec.external_ip.id == %s || (this.metadata.tenant == %s && this.metadata.project == %s && (%s)))",
		strconv.Quote(externalIPID), strconv.Quote(owner.GetTenant()), strconv.Quote(owner.GetProject()), strings.Join(conditions, " || ")), nil
}

func externalIPLookupValue(value string) error {
	for _, character := range value {
		if character < 32 || character >= 127 || character == '\\' || character == '\'' || character == '"' {
			return grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP consumer identity cannot be safely queried")
		}
	}
	return nil
}

func sameExternalIPConsumer(beforeRef *privatev1.ExternalIPLocalReference, beforeOwner *privatev1.Metadata, afterRef *privatev1.ExternalIPLocalReference, afterOwner *privatev1.Metadata) bool {
	return proto.Equal(beforeRef, afterRef) && beforeOwner.GetTenant() == afterOwner.GetTenant() && beforeOwner.GetProject() == afterOwner.GetProject()
}

func (l *externalIPLifecycle) externalIPConsumerMatches(ctx context.Context, parent *privatev1.ExternalIP, reference *privatev1.ExternalIPLocalReference, owner *privatev1.Metadata) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, grpcstatus.FromContextError(err).Err()
	}
	if parent.GetId() == "" || reference == nil {
		return false, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP consumer has incomplete identity")
	}
	id, name := reference.GetId(), reference.GetName()
	if id == parent.GetId() {
		return true, nil
	}
	if err := externalIPLookupValue(id); err != nil {
		return false, err
	}
	if id != "" {
		found, err := l.externalIPDao.List().SetFilter("this.id == " + strconv.Quote(id)).SetLimit(2).Do(ctx)
		if err != nil {
			return false, err
		}
		if found.GetTotal() < 0 || found.GetTotal() > 1 || int(found.GetTotal()) != len(found.GetItems()) {
			return false, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP canonical identity is ambiguous")
		}
		if found.GetTotal() == 1 {
			if name != "" {
				return false, nil
			}
			alias, err := l.externalIPConsumerAlias(ctx, id, owner, false)
			if err != nil {
				return false, err
			}
			if alias != nil && alias.GetId() != id {
				return false, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP legacy identity is ambiguous")
			}
			return false, nil
		}
	}
	alias := name
	if id != "" {
		alias = id
	}
	resolved, err := l.externalIPConsumerAlias(ctx, alias, owner, true)
	if err != nil {
		return false, err
	}
	if id != "" && name != "" && id != name {
		byName, nameErr := l.externalIPConsumerAlias(ctx, name, owner, true)
		if nameErr != nil {
			return false, nameErr
		}
		if byName.GetId() != resolved.GetId() {
			return false, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP legacy identity is ambiguous")
		}
	}
	return resolved.GetId() == parent.GetId(), nil
}

func (l *externalIPLifecycle) externalIPConsumerAlias(ctx context.Context, name string, owner *privatev1.Metadata, required bool) (*privatev1.ExternalIP, error) {
	if name == "" || owner.GetTenant() == "" {
		return nil, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP legacy consumer has no name or owner")
	}
	for _, value := range []string{name, owner.GetTenant(), owner.GetProject()} {
		if err := externalIPLookupValue(value); err != nil {
			return nil, err
		}
	}
	filter := "this.metadata.name == " + strconv.Quote(name) + " && this.metadata.tenant == " + strconv.Quote(owner.GetTenant()) + " && this.metadata.project == " + strconv.Quote(owner.GetProject())
	response, err := l.externalIPDao.List().SetFilter(filter).SetLimit(2).Do(ctx)
	if err != nil {
		return nil, err
	}
	if response.GetTotal() == 0 && len(response.GetItems()) == 0 && !required {
		return nil, nil
	}
	if response.GetTotal() != 1 || len(response.GetItems()) != 1 {
		return nil, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP legacy identity cannot be resolved unambiguously")
	}
	return response.GetItems()[0], nil
}

func (l *externalIPLifecycle) externalIPAttachments(ctx context.Context, parent *privatev1.ExternalIP) ([]*privatev1.ExternalIPAttachment, error) {
	filter, err := externalIPConsumerFilter(parent.GetId(), parent.GetMetadata().GetName(), parent.GetMetadata())
	if err != nil {
		return nil, err
	}
	response, err := l.externalIPAttachmentDao.List().SetFilter(filter).SetLimit(1000).Do(ctx)
	if err != nil {
		return nil, err
	}
	if response.GetTotal() > 1000 {
		return nil, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP has more than 1000 consumer candidates")
	}
	if int(response.GetTotal()) != len(response.GetItems()) {
		return nil, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP consumer candidate list is incomplete")
	}
	var matches []*privatev1.ExternalIPAttachment
	for _, attachment := range response.GetItems() {
		match, resolveErr := l.externalIPConsumerMatches(ctx, parent, attachment.GetSpec().GetExternalIp(), attachment.GetMetadata())
		if resolveErr != nil {
			return nil, resolveErr
		}
		if match {
			matches = append(matches, attachment)
		}
	}
	return matches, nil
}

func (l *externalIPLifecycle) externalIPNATGateways(ctx context.Context, parent *privatev1.ExternalIP) ([]*privatev1.NATGateway, error) {
	filter, err := externalIPConsumerFilter(parent.GetId(), parent.GetMetadata().GetName(), parent.GetMetadata())
	if err != nil {
		return nil, err
	}
	response, err := l.natGatewayDao.List().SetFilter(filter).SetLimit(1000).Do(ctx)
	if err != nil {
		return nil, err
	}
	if response.GetTotal() > 1000 {
		return nil, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP has more than 1000 consumer candidates")
	}
	if int(response.GetTotal()) != len(response.GetItems()) {
		return nil, grpcstatus.Error(grpccodes.FailedPrecondition, "ExternalIP consumer candidate list is incomplete")
	}
	var matches []*privatev1.NATGateway
	for _, gateway := range response.GetItems() {
		match, resolveErr := l.externalIPConsumerMatches(ctx, parent, gateway.GetSpec().GetExternalIp(), gateway.GetMetadata())
		if resolveErr != nil {
			return nil, resolveErr
		}
		if match {
			matches = append(matches, gateway)
		}
	}
	return matches, nil
}

func (l *externalIPLifecycle) settleAttachmentParent(
	ctx context.Context,
	parent *privatev1.ExternalIP,
	before, after *privatev1.ExternalIPAttachment,
) error {
	wasReady := before.GetStatus().GetState() == privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY
	isReady := after.GetStatus().GetState() == privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_READY
	if wasReady == isReady {
		return nil
	}
	transition := after.GetStatus().GetStateTransitionTime()
	if transition == nil {
		return grpcstatus.Error(grpccodes.InvalidArgument, "settled ExternalIPAttachment transition requires status.state_transition_time")
	}
	if !parent.HasStatus() {
		parent.SetStatus(&privatev1.ExternalIPStatus{})
	}
	if isReady {
		attribution, err := buildExternalIPAttribution(after)
		if err != nil {
			return grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid ExternalIP attribution: %s", err)
		}
		parent.GetStatus().SetAttached(true)
		parent.GetStatus().SetAttribution(attribution)
		parent.GetStatus().SetAttachmentTransitionTime(proto.Clone(transition).(*timestamppb.Timestamp))
	} else {
		parent.GetStatus().SetAttached(false)
		parent.GetStatus().ClearAttribution()
		parent.GetStatus().SetAttachmentTransitionTime(proto.Clone(transition).(*timestamppb.Timestamp))
	}
	_, err := l.externalIPDao.Update().SetObject(parent).Do(ctx)
	return err
}

func buildExternalIPAttribution(attachment *privatev1.ExternalIPAttachment) (*privatev1.ExternalIPAttribution, error) {
	spec := attachment.GetSpec()
	switch {
	case spec.HasComputeInstance():
		if spec.GetComputeInstance().GetId() == "" {
			return nil, errors.New("compute instance attribution requires a non-empty id")
		}
		if spec.GetTargetEndpoint() != privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_UNSPECIFIED {
			return nil, errors.New("compute instance attribution cannot have a target endpoint")
		}
		return privatev1.ExternalIPAttribution_builder{
			ComputeInstance: proto.Clone(spec.GetComputeInstance()).(*privatev1.ComputeInstanceLocalReference),
		}.Build(), nil
	case spec.HasCluster():
		if spec.GetCluster().GetId() == "" {
			return nil, errors.New("cluster attribution requires a non-empty id")
		}
		endpoint := spec.GetTargetEndpoint()
		if endpoint != privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_API && endpoint != privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_INGRESS {
			return nil, errors.New("cluster attribution requires a valid target endpoint")
		}
		return privatev1.ExternalIPAttribution_builder{
			Cluster:  proto.Clone(spec.GetCluster()).(*privatev1.ClusterLocalReference),
			Endpoint: endpoint,
		}.Build(), nil
	case spec.HasBaremetalInstance():
		if spec.GetBaremetalInstance().GetId() == "" {
			return nil, errors.New("bare metal attribution requires a non-empty id")
		}
		if spec.GetTargetEndpoint() != privatev1.ExternalIPAttachmentEndpoint_EXTERNAL_IP_ATTACHMENT_ENDPOINT_UNSPECIFIED {
			return nil, errors.New("bare metal attribution cannot have a target endpoint")
		}
		return privatev1.ExternalIPAttribution_builder{
			BaremetalInstance: proto.Clone(spec.GetBaremetalInstance()).(*privatev1.BareMetalInstanceLocalReference),
		}.Build(), nil
	default:
		return nil, errors.New("ExternalIPAttachment has no attribution target")
	}
}

// settleNATGatewayParent records the consuming NATGateway on the parent
// ExternalIP status, so a single read of the ExternalIP reports which resource
// uses it. The create path has already locked the parent and verified that no
// attachment or other NATGateway holds it.
func (l *externalIPLifecycle) settleNATGatewayParent(
	ctx context.Context,
	natGateway *privatev1.NATGateway,
) error {
	externalIPID := refKey(natGateway.GetSpec().GetExternalIp())
	if externalIPID == "" {
		return errors.New("NAT gateway has an incomplete reference")
	}
	parentResponse, err := l.externalIPDao.Get().SetId(externalIPID).SetLock(true).Do(ctx)
	if err != nil {
		return err
	}
	parent := parentResponse.GetObject()
	attribution, err := buildNATGatewayAttribution(natGateway)
	if err != nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid ExternalIP attribution: %s", err)
	}
	if !parent.HasStatus() {
		parent.SetStatus(&privatev1.ExternalIPStatus{})
	}
	parent.GetStatus().SetAttribution(attribution)
	parent.GetStatus().SetAttachmentTransitionTime(timestamppb.Now())
	_, err = l.externalIPDao.Update().SetObject(parent).Do(ctx)
	return err
}

func buildNATGatewayAttribution(natGateway *privatev1.NATGateway) (*privatev1.ExternalIPAttribution, error) {
	if natGateway.GetId() == "" {
		return nil, errors.New("NAT gateway attribution requires a non-empty id")
	}
	return privatev1.ExternalIPAttribution_builder{
		NatGateway: privatev1.NATGatewayLocalReference_builder{
			Id:   natGateway.GetId(),
			Name: natGateway.GetMetadata().GetName(),
		}.Build(),
	}.Build(), nil
}

// releaseNATGatewayParent clears the consuming NATGateway from the parent
// ExternalIP status. NAT gateways created before the attribution settled have
// none recorded, so the parent stays unchanged.
func (l *externalIPLifecycle) releaseNATGatewayParent(
	ctx context.Context,
	parent *privatev1.ExternalIP,
	natGateway *privatev1.NATGateway,
) error {
	if parent.GetStatus().GetAttribution().GetNatGateway().GetId() != natGateway.GetId() {
		return nil
	}
	parent.GetStatus().ClearAttribution()
	parent.GetStatus().SetAttachmentTransitionTime(timestamppb.Now())
	_, err := l.externalIPDao.Update().SetObject(parent).Do(ctx)
	return err
}

func (l *externalIPLifecycle) deleteAttachment(ctx context.Context, id string) (*privatev1.ExternalIPAttachment, error) {
	parent, attachment, _, err := l.lockAttachment(ctx, id)
	if err != nil {
		return nil, err
	}
	if attachment.GetStatus().GetState() != privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING {
		before := proto.Clone(attachment).(*privatev1.ExternalIPAttachment)
		after := proto.Clone(attachment).(*privatev1.ExternalIPAttachment)
		if !after.HasStatus() {
			after.SetStatus(&privatev1.ExternalIPAttachmentStatus{})
		}
		after.GetStatus().SetState(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING)
		after.GetStatus().SetStateTransitionTime(timestamppb.Now())
		if _, err = l.externalIPAttachmentDao.Update().SetObject(after).Do(ctx); err != nil {
			return nil, err
		}
		if err = l.settleAttachmentParent(ctx, parent, before, after); err != nil {
			return nil, err
		}
	}
	deleteResponse, err := l.externalIPAttachmentDao.Delete().SetId(id).Do(ctx)
	if err != nil {
		return nil, err
	}
	return deleteResponse.GetObject(), nil
}

func (l *externalIPLifecycle) deleteAttachmentAndExternalIP(ctx context.Context, attachmentID, externalIPID string) error {
	parent, attachment, _, err := l.lockAttachment(ctx, attachmentID)
	if err != nil {
		return err
	}
	if refKey(attachment.GetSpec().GetExternalIp()) != externalIPID {
		return errors.New("external IP attachment reference does not match its parent")
	}
	if attachment.GetStatus().GetState() != privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING {
		before := proto.Clone(attachment).(*privatev1.ExternalIPAttachment)
		after := proto.Clone(attachment).(*privatev1.ExternalIPAttachment)
		if !after.HasStatus() {
			after.SetStatus(&privatev1.ExternalIPAttachmentStatus{})
		}
		after.GetStatus().SetState(privatev1.ExternalIPAttachmentState_EXTERNAL_IP_ATTACHMENT_STATE_DELETING)
		after.GetStatus().SetStateTransitionTime(timestamppb.Now())
		if _, err = l.externalIPAttachmentDao.Update().SetObject(after).Do(ctx); err != nil {
			return err
		}
		if err = l.settleAttachmentParent(ctx, parent, before, after); err != nil {
			return err
		}
	}
	if _, err = l.externalIPAttachmentDao.Delete().SetId(attachmentID).Do(ctx); err != nil {
		return err
	}
	// A successful Delete only means the attachment is marked for deletion when
	// it still has finalizers. The locked attachment snapshot has the finalizer
	// set, so use it here instead of probing with Get: DAO not-found errors are
	// reported to the transaction even when handled, which would roll back the
	// parent deletion.
	if len(attachment.GetMetadata().GetFinalizers()) > 0 {
		// Keep the ExternalIP until the attachment is fully gone so its
		// provider-side detach can finish first.
		return nil
	}
	if err = l.lockExternalIPConsumers(ctx, parent); err != nil {
		return err
	}
	if err = l.ensureExternalIPAvailableExcept(
		ctx, parent.GetId(), parent.GetMetadata().GetName(), attachmentID,
	); err != nil {
		return err
	}
	_, err = l.deleteLockedExternalIP(ctx, parent)
	return err
}

func (l *externalIPLifecycle) deleteAutoCreatedExternalIPs(ctx context.Context, ownerID string) error {
	filter := autoCreatedExternalIPFilter(ownerID)
	eipList, err := l.externalIPDao.List().SetFilter(filter).Do(ctx)
	if err != nil {
		return fmt.Errorf("failed to list ExternalIPs: %w", err)
	}
	for _, externalIP := range eipList.GetItems() {
		// Only the workload servers create automatic ExternalIPs with the system
		// creator. Ignore tenant-created objects that copy the owner labels.
		if externalIP.GetMetadata().GetCreator() != systemCreator {
			continue
		}
		// The paired auto-created attachment path may already have started deleting this EIP.
		// Its finalizer keeps it visible until the operator completes cleanup.
		if externalIP.GetMetadata().HasDeletionTimestamp() {
			continue
		}
		if l.externalIPAttachmentDao != nil {
			filter, err := externalIPConsumerFilter(externalIP.GetId(), externalIP.GetMetadata().GetName(), externalIP.GetMetadata())
			if err != nil {
				return fmt.Errorf("failed to build ExternalIPAttachment filter for ExternalIP %s: %w",
					externalIP.GetId(), err)
			}
			attachments, err := l.externalIPAttachmentDao.List().
				SetFilter(filter).
				SetLimit(1).
				Do(ctx)
			if err != nil {
				return fmt.Errorf("failed to check ExternalIPAttachment references for ExternalIP %s: %w",
					externalIP.GetId(), err)
			}
			if len(attachments.GetItems()) > 0 {
				// The parent deletion can proceed, but the ExternalIP release must
				// wait until every attachment finalizer has completed.
				continue
			}
		}
		if _, err := l.deleteExternalIP(ctx, externalIP.GetId()); err != nil {
			return err
		}
	}
	return nil
}

func autoCreatedExternalIPFilter(ownerID string) string {
	return fmt.Sprintf(
		"(this.metadata.labels['%s'] == 'true' && this.metadata.labels['%s'] == %s) || "+
			"(this.metadata.labels['%s'] == 'true' && this.metadata.labels['%s'] == %s)",
		autoCreatedLabel, autoCreatedForLabel, strconv.Quote(ownerID),
		autoProvisionedLabel, autoProvisionedForLabel, strconv.Quote(ownerID),
	)
}

func autoCreatedExternalIPAttachmentFilter(ownerID string) string {
	return fmt.Sprintf(
		"(this.metadata.labels['%s'] == 'true' && this.metadata.labels['%s'] == %s) || "+
			"(this.metadata.labels['%s'] == 'true' && this.metadata.labels['%s'] == %s)",
		autoCreatedLabel, autoCreatedForLabel, strconv.Quote(ownerID),
		autoProvisionedLabel, autoProvisionedForLabel, strconv.Quote(ownerID),
	)
}

func (l *externalIPLifecycle) rejectManualAttachmentDelete(
	ctx context.Context,
	targetKind string,
	targetID string,
	targetMetadata *privatev1.Metadata,
) error {
	return rejectDeleteIfReferenced(ctx, nil, l.externalIPAttachmentDao, "ExternalIPAttachment", targetKind, targetID,
		targetMetadata, func(attachment *privatev1.ExternalIPAttachment) bool {
			spec := attachment.GetSpec()
			var referenced bool
			switch targetKind {
			case "ComputeInstance":
				referenced = referenceMatches(spec.GetComputeInstance(), targetID, targetMetadata)
			case "Cluster":
				referenced = referenceMatches(spec.GetCluster(), targetID, targetMetadata)
			case "BareMetalInstance":
				referenced = referenceMatches(spec.GetBaremetalInstance(), targetID, targetMetadata)
			}
			if !referenced {
				return false
			}
			// Only non-automatic attachments block the delete; the automatic ones are deleted with the workload.
			return !isAutomatic(attachment.GetMetadata()) ||
				attachment.GetMetadata().GetLabels()[autoCreatedForLabel] != targetID
		})
}

func (l *externalIPLifecycle) deleteExternalIP(ctx context.Context, id string) (*privatev1.ExternalIP, error) {
	parentResponse, err := l.externalIPDao.Get().SetId(id).SetLock(true).Do(ctx)
	if err != nil {
		return nil, err
	}
	if err = l.lockExternalIPConsumers(ctx, parentResponse.GetObject()); err != nil {
		return nil, err
	}
	externalIP := parentResponse.GetObject()
	if err = l.ensureExternalIPAvailable(ctx, id, externalIP.GetMetadata().GetName()); err != nil {
		return nil, err
	}
	return l.deleteLockedExternalIP(ctx, externalIP)
}

// deleteLockedExternalIP marks a locked ExternalIP DELETING and deletes it, in one transaction. DELETING is dated at the
// time the delete is accepted, as the design requires, and later feedback does not move that time. The allocation
// meter bills through DELETING until the physical deletion. Every delete path (the API, the workload cascades and the
// attachment cascades) ends here, after its guards passed.
func (l *externalIPLifecycle) deleteLockedExternalIP(ctx context.Context, externalIP *privatev1.ExternalIP) (*privatev1.ExternalIP, error) {
	if err := markDeleting(ctx, l.externalIPDao, externalIP); err != nil {
		return nil, err
	}
	deleteResponse, err := l.externalIPDao.Delete().SetId(externalIP.GetId()).Do(ctx)
	if err != nil {
		return nil, err
	}
	return deleteResponse.GetObject(), nil
}

func (l *externalIPLifecycle) deleteLockedNATGateway(
	ctx context.Context,
	parent *privatev1.ExternalIP,
	natGateway *privatev1.NATGateway,
) (*privatev1.NATGateway, error) {
	deleteResponse, err := l.natGatewayDao.Delete().SetId(natGateway.GetId()).Do(ctx)
	if err != nil {
		return nil, err
	}
	if err = l.releaseNATGatewayParent(ctx, parent, natGateway); err != nil {
		return nil, err
	}
	return deleteResponse.GetObject(), nil
}
