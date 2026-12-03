/*
Copyright 2025.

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

package controller

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

// ErrTenantBeingDeleted is returned by getTenant when the tenant exists but has DeletionTimestamp set.
var ErrTenantBeingDeleted = errors.New("tenant is being deleted")

// getTenant gets the tenant object from the local cluster.
// If the tenant is not found, returns nil and error.
// If the tenant has DeletionTimestamp, returns an error so the controller requeues (does not clear the instance's tenant reference).
func (r *ComputeInstanceReconciler) getTenant(ctx context.Context, instance *v1alpha1.ComputeInstance) (*v1alpha1.Tenant, error) {
	tenantName, exists := instance.GetAnnotations()[osacTenantKey]
	if !exists || tenantName == "" {
		return nil, fmt.Errorf("tenant information for compute instance %s not found", instance.GetName())
	}

	tenant := &v1alpha1.Tenant{}
	err := r.Get(ctx, client.ObjectKey{Namespace: r.TenantNamespace, Name: tenantName}, tenant)
	if err != nil {
		return nil, err
	}

	if !tenant.DeletionTimestamp.IsZero() {
		return nil, fmt.Errorf("%w: %s", ErrTenantBeingDeleted, tenant.GetName())
	}

	instance.SetTenantReferenceName(tenant.GetName())
	instance.SetTenantReferenceNamespace(tenant.GetNamespace())

	return tenant, nil
}

// resolveVMNamespace returns an empty namespace and no error while placement is pending.
func resolveVMNamespace(
	ctx context.Context,
	reader client.Reader,
	instanceID string,
	tenantKey client.ObjectKey,
	networkingNamespace string,
	providerNetworkingEnabled bool,
) (string, error) {
	if instanceID == "" {
		return "", errors.New("ComputeInstance ID is required to resolve the VM namespace")
	}

	if !providerNetworkingEnabled {
		tenant, err := getNonDeletingTenant(ctx, reader, tenantKey)
		if err != nil {
			return "", err
		}
		if tenant.Status.Phase != v1alpha1.TenantPhaseReady {
			return "", nil
		}
		return tenantVMNamespace(tenant), nil
	}

	attachment, err := getComputeInstanceNetworkAttachment(ctx, reader, networkingNamespace, instanceID)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get NetworkAttachment for ComputeInstance %s: %w", instanceID, err)
	}
	target := attachment.Spec.Target
	if attachment.Annotations[osacTenantKey] != tenantKey.Name ||
		target.Kind != v1alpha1.NetworkAttachmentTargetComputeInstance || target.ID != instanceID {
		return "", fmt.Errorf("NetworkAttachment %s does not match the owner and tenant for ComputeInstance %s", attachment.Name, instanceID)
	}
	if !attachment.DeletionTimestamp.IsZero() {
		return "", nil
	}
	return vmAttachmentNamespace(attachment), nil
}

func getNonDeletingTenant(ctx context.Context, reader client.Reader, key client.ObjectKey) (*v1alpha1.Tenant, error) {
	tenant := &v1alpha1.Tenant{}
	if err := reader.Get(ctx, key, tenant); err != nil {
		return nil, fmt.Errorf("get tenant %s: %w", key, err)
	}
	if !tenant.DeletionTimestamp.IsZero() {
		return nil, fmt.Errorf("%w: %s", ErrTenantBeingDeleted, key)
	}
	return tenant, nil
}

func tenantVMNamespace(tenant *v1alpha1.Tenant) string {
	if tenant.Status.Namespace != "" {
		return tenant.Status.Namespace
	}
	return tenant.Name
}

func getComputeInstanceNetworkAttachment(ctx context.Context, reader client.Reader, namespace, id string) (*v1alpha1.NetworkAttachment, error) {
	key := client.ObjectKey{
		Namespace: namespace,
		Name:      v1alpha1.NetworkAttachmentName(v1alpha1.NetworkAttachmentTargetComputeInstance, id, ""),
	}
	attachment := &v1alpha1.NetworkAttachment{}
	return attachment, reader.Get(ctx, key, attachment)
}

func vmAttachmentNamespace(attachment *v1alpha1.NetworkAttachment) string {
	if attachment.Status.VMAttachment == nil {
		return ""
	}
	return attachment.Status.VMAttachment.Namespace
}

func labelSelectorFromComputeInstanceInstance(instance *v1alpha1.ComputeInstance) client.MatchingLabels {
	return client.MatchingLabels{
		osacComputeInstanceNameLabel: instance.GetName(),
	}
}
