/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package tenant

import (
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// OnboardingReasonKey identifies an onboarding condition status/reason pair.
type OnboardingReasonKey struct {
	ConditionType privatev1.TenantConditionType
	Status        privatev1.ConditionStatus
	Reason        string
}

// OnboardingReasonDefinition is the approved projection for a reason key.
type OnboardingReasonDefinition struct {
	Reason  string
	State   OnboardingComponentState
	Message string
}

var onboardingReasons = map[OnboardingReasonKey]OnboardingReasonDefinition{
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "AllResourcesReady",
	}: {
		Reason:  "AllResourcesReady",
		State:   OnboardingComponentStateSucceeded,
		Message: "Default networking resources are ready",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "ReservedTenant",
	}: {
		Reason:  "ReservedTenant",
		State:   OnboardingComponentStateSucceeded,
		Message: "Reserved tenants do not require default networking",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "ProvisioningDisabled",
	}: {
		Reason:  "ProvisioningDisabled",
		State:   OnboardingComponentStateSucceeded,
		Message: "Default networking is ready; provider extras are disabled",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "ResourcesPending",
	}: {
		Reason:  "ResourcesPending",
		State:   OnboardingComponentStateInProgress,
		Message: "Default networking resources are pending",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "ResourceFailed",
	}: {
		Reason:  "ResourceFailed",
		State:   OnboardingComponentStateFailed,
		Message: "Default networking resources failed",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "Deleting",
	}: {
		Reason:  "Deleting",
		State:   OnboardingComponentStateFailed,
		Message: "Default networking resources are being deleted",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "Found",
	}: {
		Reason:  "StorageReady",
		State:   OnboardingComponentStateSucceeded,
		Message: "Workload storage onboarding completed successfully",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "StorageReady",
	}: {
		Reason:  "StorageReady",
		State:   OnboardingComponentStateSucceeded,
		Message: "Workload storage onboarding completed successfully",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "StorageReadyPending",
	}: {
		Reason:  "StorageReadyPending",
		State:   OnboardingComponentStateInProgress,
		Message: "Waiting for workload storage onboarding to complete",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "NotFound",
	}: {
		Reason:  "StorageResourcesMissing",
		State:   OnboardingComponentStateFailed,
		Message: "Required workload storage resources are missing",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "MultipleFound",
	}: {
		Reason:  "StorageResourcesAmbiguous",
		State:   OnboardingComponentStateFailed,
		Message: "Multiple matching workload storage resources were found",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "StorageResourcesMissing",
	}: {
		Reason:  "StorageResourcesMissing",
		State:   OnboardingComponentStateFailed,
		Message: "Required workload storage resources are missing",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "StorageResourcesAmbiguous",
	}: {
		Reason:  "StorageResourcesAmbiguous",
		State:   OnboardingComponentStateFailed,
		Message: "Multiple matching workload storage resources were found",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
		Reason:        "StorageReadyStatusUnknown",
	}: {
		Reason:  "StorageReadyStatusUnknown",
		State:   OnboardingComponentStateFailed,
		Message: "Workload storage onboarding status is unknown",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
		Reason:        "StorageReadyStatusAmbiguous",
	}: {
		Reason:  "StorageReadyStatusAmbiguous",
		State:   OnboardingComponentStateFailed,
		Message: "Multiple hubs report workload storage onboarding status",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "NamespaceReady",
	}: {
		Reason:  "SecretStorageReady",
		State:   OnboardingComponentStateSucceeded,
		Message: "Secret storage is ready",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "SecretStorageReady",
	}: {
		Reason:  "SecretStorageReady",
		State:   OnboardingComponentStateSucceeded,
		Message: "Secret storage is ready",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "VaultProvisioningPending",
	}: {
		Reason:  "SecretStorageProvisioningPending",
		State:   OnboardingComponentStateInProgress,
		Message: "Secret storage provisioning is pending",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "ProvisionFailed",
	}: {
		Reason:  "SecretStorageProvisionFailed",
		State:   OnboardingComponentStateFailed,
		Message: "Failed to provision the tenant secret store",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "SecretStorageProvisioningPending",
	}: {
		Reason:  "SecretStorageProvisioningPending",
		State:   OnboardingComponentStateInProgress,
		Message: "Secret storage provisioning is pending",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_VAULT_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "SecretStorageProvisionFailed",
	}: {
		Reason:  "SecretStorageProvisionFailed",
		State:   OnboardingComponentStateFailed,
		Message: "Failed to provision the tenant secret store",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_TRUE,
		Reason:        "CredentialsReady",
	}: {
		Reason:  "CredentialsReady",
		State:   OnboardingComponentStateSucceeded,
		Message: "Breakglass credentials are stored securely",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "CredentialPersistencePending",
	}: {
		Reason:  "CredentialPersistencePending",
		State:   OnboardingComponentStateInProgress,
		Message: "Breakglass credential persistence is pending",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "CredentialPersistenceFailed",
	}: {
		Reason:  "CredentialPersistenceFailed",
		State:   OnboardingComponentStateFailed,
		Message: "Failed to store breakglass credentials securely",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
		Reason:        "CredentialPersistenceStatusUnknown",
	}: {
		Reason:  "CredentialPersistenceStatusUnknown",
		State:   OnboardingComponentStateFailed,
		Message: "Breakglass credential status is unknown",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
		Reason:        "VaultPrerequisitePending",
	}: {
		Reason:  "VaultPrerequisitePending",
		State:   OnboardingComponentStateInProgress,
		Message: "Secret Storage must succeed before Breakglass",
	},
	{
		ConditionType: privatev1.TenantConditionType_TENANT_CONDITION_TYPE_BREAK_GLASS_CREDENTIALS_READY,
		Status:        privatev1.ConditionStatus_CONDITION_STATUS_UNSPECIFIED,
		Reason:        "VaultPrerequisiteFailed",
	}: {
		Reason:  "VaultPrerequisiteFailed",
		State:   OnboardingComponentStateFailed,
		Message: "Secret Storage did not succeed",
	},
}

var syntheticOnboardingReasons = map[string]OnboardingReasonDefinition{
	"EvidenceMissing": {
		Reason:  "EvidenceMissing",
		State:   OnboardingComponentStateFailed,
		Message: "Required onboarding evidence is missing",
	},
	"AttemptExpired": {
		Reason:  "AttemptExpired",
		State:   OnboardingComponentStateFailed,
		Message: "Onboarding attempt validity deadline passed",
	},
	"AttemptActive": {
		Reason:  "AttemptActive",
		State:   OnboardingComponentStateInProgress,
		Message: "Onboarding attempt is active",
	},
}

const genericOnboardingFailureReason = "OnboardingFailed"

func approvedOnboardingReason(
	conditionType privatev1.TenantConditionType,
	status privatev1.ConditionStatus,
	reason string,
) OnboardingReasonDefinition {
	if definition, ok := onboardingReasons[OnboardingReasonKey{
		ConditionType: conditionType,
		Status:        status,
		Reason:        reason,
	}]; ok {
		return definition
	}
	return OnboardingReasonDefinition{
		Reason:  genericOnboardingFailureReason,
		State:   OnboardingComponentStateFailed,
		Message: "Onboarding failed for an unrecognized reason",
	}
}

func syntheticOnboardingReason(reason string) OnboardingReasonDefinition {
	return syntheticOnboardingReasons[reason]
}
