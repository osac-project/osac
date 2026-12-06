/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func TestRegoGrantsWithHumanRolePermissionsEnabled(t *testing.T) {
	permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	const aapIssuer = "https://issuer.example.test"
	evaluator, err := NewEvaluator().
		SetAAPSecretReaderIssuer(aapIssuer).
		AddEmergencyServiceAccounts([]string{"emergency"}).
		SetManagedServiceAccountResolver(func(_ context.Context, clientID, tenant string) (*serviceaccounts.AuthorizationIdentity, error) {
			role := "tenant-automation"
			if tenant == SystemTenant {
				role = "osac-csi-driver"
			}
			return &serviceaccounts.AuthorizationIdentity{ClientID: clientID, Tenant: tenant, Roles: []string{role}}, nil
		}).
		SetHumanRolePermissions(func(context.Context, []string) (map[string][]*privatev1.PermissionRule, error) {
			return nil, errors.New("unexpected human Role lookup")
		}, permissionCatalog).Build()
	if err != nil {
		t.Fatal(err)
	}

	controller := AuthContext{AuthMethod: "jwt", Username: "service-account-osac-controller"}
	aap := AuthContext{
		AuthMethod: "jwt", Username: "service-account-" + aapSecretReaderClientID,
		Issuer: aapIssuer, AuthorizedParty: aapSecretReaderClientID, ClientID: aapSecretReaderClientID, Audiences: []string{Audience},
	}
	managed := AuthContext{
		AuthMethod: "jwt", Username: "automation", Groups: []any{"admins"},
		ManagedServiceAccountCandidate: true, ManagedServiceAccountClaimsValid: true,
		ManagedServiceAccountClientID: "automation", ManagedServiceAccountTenantClaim: "team",
	}
	csi := AuthContext{
		AuthMethod: "jwt", Username: "csi", RealmAccess: map[string]any{"roles": []any{"osac-csi-driver"}},
	}
	managedCSI := managed
	managedCSI.ManagedServiceAccountTenantClaim = SystemTenant
	managedCSIVMDisk := managedCSI
	managedCSIVMDisk.ComputeInstanceOwnedVolume = true
	emergencyAccounts, err := buildEmergencyServiceAccounts([]string{"emergency"})
	if err != nil {
		t.Fatal(err)
	}
	emergency := AuthContext{AuthMethod: "serviceaccount", Username: emergencyAccounts[0].(string)}
	uiBackend := AuthContext{AuthMethod: "jwt", Username: "service-account-osac-ui-backend", AuthorizedParty: "osac-ui-backend"}
	human := AuthContext{AuthMethod: "jwt", Username: "human"}
	admin := AuthContext{
		AuthMethod: "jwt", Username: "admin", RealmAccess: map[string]any{"roles": []any{CloudProviderAdminRole}},
	}

	for _, test := range []struct {
		name    string
		caller  AuthContext
		method  string
		allowed bool
	}{
		{"controller reaches private Roles", controller, privatev1.Roles_List_FullMethodName, true},
		{"AAP reads private Secrets", aap, privatev1.Secrets_Get_FullMethodName, true},
		{"AAP cannot list private Secrets", aap, privatev1.Secrets_List_FullMethodName, false},
		{"managed automation can list Roles", managed, publicv1.Roles_List_FullMethodName, true},
		{"managed automation cannot watch Events", managed, publicv1.Events_Watch_FullMethodName, false},
		{"managed automation cannot inherit admins group", managed, privatev1.Roles_List_FullMethodName, false},
		{"CSI reaches private Volumes", csi, privatev1.Volumes_List_FullMethodName, true},
		{"managed CSI creates standalone Volumes", managedCSI, privatev1.Volumes_Create_FullMethodName, true},
		{"managed CSI cannot create ComputeInstance disks", managedCSIVMDisk, privatev1.Volumes_Create_FullMethodName, false},
		{"CSI cannot access human API grants", csi, publicv1.Roles_List_FullMethodName, false},
		{"emergency account reaches private Roles", emergency, privatev1.Roles_List_FullMethodName, true},
		{"UI backend uses its existing client grant", uiBackend, publicv1.Roles_List_FullMethodName, true},
		{"human can use reflection through Rego", human, "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", true},
		{"platform admin reaches private Capabilities through Rego", admin, privatev1.Capabilities_Get_FullMethodName, true},
		{"regular user cannot reach private Capabilities", human, privatev1.Capabilities_Get_FullMethodName, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			decision, err := evaluator.Evaluate(t.Context(), &test.caller, test.method)
			if err != nil {
				t.Fatal(err)
			}
			if decision.Allowed != test.allowed {
				t.Fatalf("allowed = %t, want %t", decision.Allowed, test.allowed)
			}
		})
	}
}
