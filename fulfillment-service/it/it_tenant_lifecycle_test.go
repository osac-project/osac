/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/gomega"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func createTenant(ctx context.Context, client privatev1.TenantsClient, name string) string {
	createResponse, err := client.Create(ctx, privatev1.TenantsCreateRequest_builder{
		Object: privatev1.Tenant_builder{
			Metadata: privatev1.Metadata_builder{
				Name: name,
			}.Build(),
		}.Build(),
	}.Build())
	Expect(err).ToNot(HaveOccurred())
	id := createResponse.GetObject().GetId()
	DeferCleanup(func(cleanupCtx context.Context) {
		_, deleteErr := client.Delete(cleanupCtx, privatev1.TenantsDeleteRequest_builder{
			Id: id,
		}.Build())
		status, ok := grpcstatus.FromError(deleteErr)
		if ok && status.Code() == grpccodes.NotFound {
			return
		}
		Expect(deleteErr).ToNot(HaveOccurred())
	})
	return id
}

// waitForTenantSyncedWithFinalizers precedes whole-object updates: once the finalizers exist, a write that omits them
// is a finalizer change and needs the current version.
func waitForTenantSyncedWithFinalizers(ctx context.Context, client privatev1.TenantsClient, id string) {
	Eventually(
		func(g Gomega) {
			getResponse, err := client.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: id,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(getResponse.GetObject().GetMetadata().GetFinalizers()).To(
				ContainElements(finalizers.TenantLifecycle, finalizers.TenantOnboarding),
			)
			g.Expect(getResponse.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.TenantState_TENANT_STATE_SYNCED),
			)
		},
		time.Minute,
		time.Second,
	).Should(Succeed())
}

func deleteProject(ctx context.Context, client privatev1.ProjectsClient, id string) {
	// Recursively find and delete all the child projects:
	listFilter := fmt.Sprintf("this.metadata.project == %q && !has(this.metadata.deletion_timestamp)", id)
	listRequest := privatev1.ProjectsListRequest_builder{
		Filter: &listFilter,
	}.Build()
	for {
		listResponse, err := client.List(ctx, listRequest)
		Expect(err).ToNot(HaveOccurred())
		if listResponse.GetTotal() == 0 {
			break
		}
		listItems := listResponse.GetItems()
		for _, listItem := range listItems {
			deleteProject(ctx, client, listItem.GetId())
		}
	}

	// Delete this project, and wait for it to be fully removed::
	_, err := client.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{
		Id: id,
	}.Build())
	if err != nil && !isGRPCCode(err, grpccodes.NotFound) {
		Expect(err).ToNot(HaveOccurred())
	}
	Eventually(
		func(g Gomega) {
			_, signalErr := client.Signal(ctx, privatev1.ProjectsSignalRequest_builder{Id: id}.Build())
			if signalErr != nil && !isGRPCCode(signalErr, grpccodes.NotFound) {
				g.Expect(signalErr).ToNot(HaveOccurred())
			}
			response, err := client.Get(ctx, privatev1.ProjectsGetRequest_builder{
				Id: id,
			}.Build())
			if err == nil {
				project := response.GetObject()
				metadata := project.GetMetadata()
				g.Expect(err).To(HaveOccurred(),
					"project %q still exists: state=%s status_message=%q deletion_timestamp=%v finalizers=%v",
					id, project.GetStatus().GetState(), project.GetStatus().GetMessage(),
					metadata.GetDeletionTimestamp(), metadata.GetFinalizers())
				return
			}
			g.Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			g.Expect(ok).To(BeTrue())
			g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
		},
		time.Minute,
		time.Second,
	).Should(Succeed())
}

func deleteTenantUsers(ctx context.Context, tenant string) {
	usersClient := privatev1.NewUsersClient(tool.InternalView().AdminConn())
	listFilter := fmt.Sprintf("this.metadata.tenant == %q", tenant)
	listRequest := privatev1.UsersListRequest_builder{
		Filter: &listFilter,
	}.Build()
	listResponse, err := usersClient.List(ctx, listRequest)
	Expect(err).ToNot(HaveOccurred())
	for _, user := range listResponse.GetItems() {
		_, err := usersClient.Delete(ctx, privatev1.UsersDeleteRequest_builder{
			Id: user.GetId(),
		}.Build())
		if err != nil && !isGRPCCode(err, grpccodes.NotFound) {
			Expect(err).ToNot(HaveOccurred())
		}
		Eventually(func(g Gomega) bool {
			_, err := usersClient.Get(ctx, privatev1.UsersGetRequest_builder{Id: user.GetId()}.Build())
			if isGRPCCode(err, grpccodes.NotFound) {
				return true
			}
			g.Expect(err).ToNot(HaveOccurred())
			_, err = usersClient.Signal(ctx, privatev1.UsersSignalRequest_builder{Id: user.GetId()}.Build())
			if isGRPCCode(err, grpccodes.NotFound) {
				return true
			}
			g.Expect(err).ToNot(HaveOccurred())
			return false
		}, time.Minute, time.Second).Should(BeTrue())
	}
}

func deleteTenant(ctx context.Context, tenantsClient privatev1.TenantsClient, projectsClient privatev1.ProjectsClient,
	id, name string) {
	rootProjectFilter := fmt.Sprintf("this.metadata.name == '' && this.metadata.tenant == %q", name)
	rootProjects, err := projectsClient.List(ctx, privatev1.ProjectsListRequest_builder{
		Filter: &rootProjectFilter,
	}.Build())
	Expect(err).ToNot(HaveOccurred())
	rootProjectIDs := make([]string, 0, len(rootProjects.GetItems()))
	for _, project := range rootProjects.GetItems() {
		rootProjectIDs = append(rootProjectIDs, project.GetId())
	}

	// Delete the tenant first so its reconciler removes default networking before
	// project cleanup waits on those references.
	_, err = tenantsClient.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: id}.Build())
	if grpcstatus.Code(err) == grpccodes.FailedPrecondition {
		// A newly created tenant may not have its controller finalizer yet.
		// Wait for reconciliation to install it, then retry the deletion.
		Eventually(func(g Gomega) {
			getResponse, getErr := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
			g.Expect(getErr).ToNot(HaveOccurred())
			g.Expect(getResponse.GetObject().GetMetadata().GetFinalizers()).ToNot(BeEmpty())
		}, time.Minute, time.Second).Should(Succeed())
		_, err = tenantsClient.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: id}.Build())
	}
	if err != nil && !isGRPCCode(err, grpccodes.NotFound) {
		Expect(err).ToNot(HaveOccurred())
	}
	_, err = tenantsClient.Signal(ctx, privatev1.TenantsSignalRequest_builder{Id: id}.Build())
	if err != nil && !isGRPCCode(err, grpccodes.NotFound) {
		Expect(err).ToNot(HaveOccurred())
	}

	Eventually(
		func(g Gomega) bool {
			tenant, getErr := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
			if isGRPCCode(getErr, grpccodes.NotFound) {
				return true
			}
			g.Expect(getErr).ToNot(HaveOccurred())
			if tenant.GetObject().GetSpec().GetBreakGlassCredentialsSecret() == nil {
				return true
			}
			_, signalErr := tenantsClient.Signal(ctx, privatev1.TenantsSignalRequest_builder{Id: id}.Build())
			if signalErr != nil && !isGRPCCode(signalErr, grpccodes.NotFound) {
				g.Expect(signalErr).ToNot(HaveOccurred())
			}
			return false
		},
		3*time.Minute,
		time.Second,
	).Should(BeTrue(), "tenant deletion should clear the break-glass secret reference before project cleanup")

	// Wait on captured root project IDs because List can omit a deleting project
	// while Get still sees it. The tenant reconciler removes these after networking.
	for _, projectID := range rootProjectIDs {
		Eventually(
			func(g Gomega) bool {
				_, getErr := projectsClient.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: projectID}.Build())
				if isGRPCCode(getErr, grpccodes.NotFound) {
					return true
				}
				g.Expect(getErr).ToNot(HaveOccurred())
				_, signalErr := projectsClient.Signal(ctx, privatev1.ProjectsSignalRequest_builder{Id: projectID}.Build())
				if signalErr != nil && !isGRPCCode(signalErr, grpccodes.NotFound) {
					g.Expect(signalErr).ToNot(HaveOccurred())
				}
				return false
			},
			3*time.Minute,
			time.Second,
		).Should(BeTrue())
	}

	// The tenant finalizer waits for remaining named projects.
	listProjectsFilter := fmt.Sprintf(
		"this.metadata.tenant == %q && this.metadata.name != '' && !has(this.metadata.deletion_timestamp)", name)
	listProjectsRequest := privatev1.ProjectsListRequest_builder{
		Filter: &listProjectsFilter,
	}.Build()
	for {
		listProjectsResponse, err := projectsClient.List(ctx, listProjectsRequest)
		Expect(err).ToNot(HaveOccurred())
		if listProjectsResponse.GetTotal() == 0 {
			break
		}
		listProjectsItems := listProjectsResponse.GetItems()
		for _, listProjectItem := range listProjectsItems {
			deleteProject(ctx, projectsClient, listProjectItem.GetId())
		}
	}

	Eventually(
		func(g Gomega) {
			_, signalErr := tenantsClient.Signal(ctx, privatev1.TenantsSignalRequest_builder{Id: id}.Build())
			if signalErr != nil && !isGRPCCode(signalErr, grpccodes.NotFound) {
				g.Expect(signalErr).ToNot(HaveOccurred())
			}
			_, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: id,
			}.Build())
			g.Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			g.Expect(ok).To(BeTrue())
			g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
		},
		2*time.Minute,
		time.Second,
	).Should(Succeed())
}

func waitForTenantSynced(ctx context.Context, client privatev1.TenantsClient, id string) {
	Eventually(
		func(g Gomega) {
			getResponse, err := client.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: id,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(getResponse.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.TenantState_TENANT_STATE_SYNCED),
			)
			g.Expect(getResponse.GetObject().GetStatus().GetBreakGlassUserId()).ToNot(BeEmpty())
		},
		time.Minute,
		time.Second,
	).Should(Succeed())
}

func waitForTenantDefaultNetworkingReady(ctx context.Context, client privatev1.TenantsClient, id string) {
	Eventually(
		func(g Gomega) {
			getResponse, err := client.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: id,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())

			readyConditionFound := false
			for _, condition := range getResponse.GetObject().GetStatus().GetConditions() {
				if condition.GetType() != privatev1.TenantConditionType_TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY {
					continue
				}
				readyConditionFound = true
				g.Expect(condition.GetStatus()).To(Equal(privatev1.ConditionStatus_CONDITION_STATUS_TRUE))
				break
			}
			g.Expect(readyConditionFound).To(BeTrue(), "default networking readiness condition should be present")
		},
		2*time.Minute,
		time.Second,
	).Should(Succeed())
}

func setTenantDefaultNetworkingResourcesReady(
	ctx context.Context,
	tenantName string,
	virtualNetworksClient privatev1.VirtualNetworksClient,
	subnetsClient privatev1.SubnetsClient,
	securityGroupsClient privatev1.SecurityGroupsClient,
) {
	GinkgoHelper()

	var virtualNetworkID string
	virtualNetworkFilter := ndDefaultFilter(tenantName, "default")
	Eventually(func(g Gomega) {
		response, err := virtualNetworksClient.List(ctx, privatev1.VirtualNetworksListRequest_builder{
			Filter: &virtualNetworkFilter,
		}.Build())
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(response.GetItems()).To(HaveLen(1))
		virtualNetworkID = response.GetItems()[0].GetId()
	}, time.Minute, time.Second).Should(Succeed())
	setComputeInstanceFixtureVirtualNetworkReady(ctx, virtualNetworksClient, virtualNetworkID)

	var subnetID string
	var securityGroupID string
	subnetFilter := ndDefaultFilter(tenantName, "default-ipv4")
	securityGroupFilter := ndDefaultFilter(tenantName, "default")
	Eventually(func(g Gomega) {
		subnets, err := subnetsClient.List(ctx, privatev1.SubnetsListRequest_builder{
			Filter: &subnetFilter,
		}.Build())
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(subnets.GetItems()).To(HaveLen(1))
		subnetID = subnets.GetItems()[0].GetId()

		securityGroups, err := securityGroupsClient.List(ctx, privatev1.SecurityGroupsListRequest_builder{
			Filter: &securityGroupFilter,
		}.Build())
		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(securityGroups.GetItems()).To(HaveLen(1))
		securityGroupID = securityGroups.GetItems()[0].GetId()
	}, time.Minute, time.Second).Should(Succeed())
	setSubnetReady(ctx, subnetsClient, subnetID)
	setSecurityGroupReady(ctx, securityGroupsClient, securityGroupID)
}

func verifyTenantInKeycloak(ctx context.Context, name string) {
	code, body, err := tool.KeycloakAdminRequest(ctx, http.MethodGet,
		fmt.Sprintf("/organizations?exact=true&search=%s", name), nil)
	Expect(err).ToNot(HaveOccurred())
	Expect(code).To(Equal(http.StatusOK))
	var kcTenants []map[string]any
	Expect(json.Unmarshal(body, &kcTenants)).To(Succeed())
	Expect(kcTenants).ToNot(BeEmpty())
}

func verifyTenantRemovedFromKeycloak(ctx context.Context, name string) {
	Eventually(
		func(g Gomega) {
			code, body, err := tool.KeycloakAdminRequest(ctx, http.MethodGet,
				fmt.Sprintf("/organizations?exact=true&search=%s", name), nil)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(code).To(Equal(http.StatusOK))
			var kcTenants []map[string]any
			g.Expect(json.Unmarshal(body, &kcTenants)).To(Succeed())
			g.Expect(kcTenants).To(BeEmpty())
		},
		// Keycloak organization deletion can complete asynchronously after the
		// Fulfillment tenant and its finalizer have already been removed.
		2*time.Minute,
		time.Second,
	).Should(Succeed())
}

func findBreakGlassRoleBinding(ctx context.Context, bindings privatev1.RoleBindingsClient, tenantName string) *privatev1.RoleBinding {
	GinkgoHelper()
	filter := fmt.Sprintf("this.metadata.tenant == %q && this.metadata.deletion_timestamp == null", tenantName)
	list, err := bindings.List(ctx, privatev1.RoleBindingsListRequest_builder{Filter: &filter}.Build())
	Expect(err).NotTo(HaveOccurred())
	matches := slices.DeleteFunc(list.GetItems(), func(binding *privatev1.RoleBinding) bool {
		role := binding.GetSpec().GetRole()
		return role.GetName() != "tenant-idp-manager" || role.GetTenant() != auth.SharedTenant
	})
	Expect(matches).To(HaveLen(1), "tenant %q must have one live break-glass binding", tenantName)
	return matches[0]
}

func waitForBreakGlassRoleBinding(
	ctx context.Context, tenants privatev1.TenantsClient, bindings privatev1.RoleBindingsClient,
	users privatev1.UsersClient, tenantName, tenantID string,
) *privatev1.RoleBinding {
	GinkgoHelper()
	waitForTenantSynced(ctx, tenants, tenantID)
	tenant, err := tenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: tenantID}.Build())
	Expect(err).NotTo(HaveOccurred())
	binding := findBreakGlassRoleBinding(ctx, bindings, tenantName)
	Expect(binding.GetSpec().GetUsers()).To(HaveLen(1), "break-glass binding %q must reference one user", binding.GetId())
	userID := binding.GetSpec().GetUsers()[0].GetId()
	userResponse, err := users.Get(ctx, privatev1.UsersGetRequest_builder{Id: userID}.Build())
	Expect(err).NotTo(HaveOccurred())
	user := userResponse.GetObject()
	Expect(user.GetMetadata().GetTenant()).To(Equal(tenantName))
	Expect(user.GetSpec().GetEnabled()).To(BeTrue())
	Expect(user.GetStatus().GetKeycloakUserId()).To(Equal(tenant.GetObject().GetStatus().GetBreakGlassUserId()))

	// The tenant controller marks SYNCED after creating the binding. Wait for
	// Keycloak projection before the test client can acquire and cache a token.
	waitCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request := privatev1.RoleBindingsGetRequest_builder{Id: binding.GetId()}.Build()
	Eventually(waitCtx, func() error {
		response, err := bindings.Get(waitCtx, request)
		if err != nil {
			return StopTrying("could not read the break-glass binding").Wrap(err)
		}
		current := response.GetObject()
		if current.GetMetadata().HasDeletionTimestamp() {
			return StopTrying("break-glass binding is being deleted")
		}
		status := current.GetStatus()
		state := status.GetState()
		if state == privatev1.RoleBindingState_ROLE_BINDING_STATE_FAILED {
			return StopTrying(fmt.Sprintf("break-glass binding reconciliation failed: %s", status.GetMessage()))
		}
		synced := slices.ContainsFunc(status.GetUsers(), func(user *privatev1.UserReference) bool {
			return user.GetId() == userID
		})
		if state != privatev1.RoleBindingState_ROLE_BINDING_STATE_READY || !synced {
			return fmt.Errorf("binding state=%s, expected user synced=%t, status message=%q", state, synced, status.GetMessage())
		}
		binding = current
		return nil
	}, time.Minute, time.Second).Should(Succeed(),
		"tenant %q break-glass binding %q must be READY with user %q in status.users", tenantName, binding.GetId(), userID)
	return binding
}

// loginAsBreakGlass creates a gRPC connection authenticated as the break-glass user
// for the given tenant. It waits for the tenant to reach SYNCED, retrieves or sets
// the break-glass password, clears the UPDATE_PASSWORD required action, and returns
// a gRPC connection and the token source. The connection is registered for cleanup.
func loginAsBreakGlass(
	ctx context.Context,
	client privatev1.TenantsClient,
	name, id string,
) (*grpc.ClientConn, auth.TokenSource) {
	var breakGlassUserId string
	var testBreakGlassUsername string
	var testBreakGlassPassword string
	Eventually(
		func(g Gomega) {
			getResponse, err := client.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: id,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			status := getResponse.GetObject().GetStatus()
			g.Expect(status.GetState()).To(
				Equal(privatev1.TenantState_TENANT_STATE_SYNCED),
			)
			g.Expect(status.GetBreakGlassUserId()).ToNot(BeEmpty())
			breakGlassUserId = status.GetBreakGlassUserId()
		},
		time.Minute,
		time.Second,
	).Should(Succeed())

	if testBreakGlassPassword == "" {
		testBreakGlassPassword = "test-break-glass-pass-123!"
		testBreakGlassUsername = fmt.Sprintf("%s-osac-break-glass", name)
	}

	code, _, err := tool.KeycloakAdminRequest(ctx, http.MethodPut,
		fmt.Sprintf("/users/%s/reset-password", breakGlassUserId),
		map[string]any{
			"type":      "password",
			"value":     testBreakGlassPassword,
			"temporary": false,
		})
	Expect(err).ToNot(HaveOccurred())
	Expect(code).To(Equal(http.StatusNoContent))

	code, _, err = tool.KeycloakAdminRequest(ctx, http.MethodPut,
		fmt.Sprintf("/users/%s", breakGlassUserId),
		map[string]any{
			"requiredActions": []string{},
		})
	Expect(err).ToNot(HaveOccurred())
	Expect(code).To(Equal(http.StatusNoContent))

	tokenSource, err := tool.makeKeycloakTokenSource(ctx, testBreakGlassUsername, testBreakGlassPassword)
	Expect(err).ToNot(HaveOccurred())

	conn, err := tool.makeGrpcConn(internalServiceAddr, tokenSource)
	Expect(err).ToNot(HaveOccurred())
	DeferCleanup(func() {
		_ = conn.Close()
	})

	return conn, tokenSource
}

var _ = Describe("Tenant lifecycle", Label("area:core"), func() {
	var (
		tenantsClient  privatev1.TenantsClient
		projectsClient privatev1.ProjectsClient
	)

	BeforeEach(func() {
		tenantsClient = privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		projectsClient = privatev1.NewProjectsClient(tool.InternalView().AdminConn())
	})

	It("CRUD happy flow", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, tenantsClient, name)

		By("Waiting for tenant to reach SYNCED state")
		waitForTenantSynced(ctx, tenantsClient, id)

		By("Verifying tenant fields via Get")
		getResponse, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
			Id: id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := getResponse.GetObject()
		Expect(object.GetMetadata().GetName()).To(Equal(name))
		Expect(object.GetStatus().GetBreakGlassUserId()).ToNot(BeEmpty())
		Expect(object.GetStatus().GetIdpTenantName()).To(Equal(name))

		By("Verifying tenant appears in List")
		listResponse, err := tenantsClient.List(ctx, privatev1.TenantsListRequest_builder{}.Build())
		Expect(err).ToNot(HaveOccurred())
		ids := make([]string, len(listResponse.GetItems()))
		for i, item := range listResponse.GetItems() {
			ids[i] = item.GetId()
		}
		Expect(ids).To(ContainElement(id))

		By("Verifying tenant exists in Keycloak")
		verifyTenantInKeycloak(ctx, name)

		By("Deleting tenant")
		deleteTenant(ctx, tenantsClient, projectsClient, id, name)

		By("Waiting for tenant to return NotFound")
		Eventually(
			func(g Gomega) {
				_, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			},
			time.Minute,
			time.Second,
		).Should(Succeed())

		By("Verifying tenant removed from Keycloak")
		verifyTenantRemovedFromKeycloak(ctx, name)
	})

	It("deletes a tenant with a tenant-level User and a root-project Secret", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())
		userName := name + "-user"
		id := createTenant(ctx, tenantsClient, name)

		By("Waiting for tenant to reach SYNCED state")
		waitForTenantSynced(ctx, tenantsClient, id)

		By("Creating a tenant-level User in the root project")
		usersClient := privatev1.NewUsersClient(tool.InternalView().AdminConn())
		createdUser, err := usersClient.Create(ctx, privatev1.UsersCreateRequest_builder{
			Object: privatev1.User_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   userName,
					Tenant: name,
				}.Build(),
				Spec: privatev1.UserSpec_builder{
					Username: userName,
					Email:    userName + "@example.com",
					Enabled:  true,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		userID := createdUser.GetObject().GetId()
		Expect(createdUser.GetObject().GetMetadata().GetProject()).To(BeEmpty())

		By("Creating a Secret in the root project")
		secretsClient := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
		createdSecret, err := secretsClient.Create(ctx, privatev1.SecretsCreateRequest_builder{
			Object: privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name:   name + "-secret",
					Tenant: name,
				}.Build(),
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		secretID := createdSecret.GetObject().GetId()

		By("Deleting the tenant and allowing controllers to remove its scoped resources")
		deleteTenant(ctx, tenantsClient, projectsClient, id, name)

		By("Verifying the tenant User and project Secret are archived")
		_, err = usersClient.Get(ctx, privatev1.UsersGetRequest_builder{Id: userID}.Build())
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
		_, err = secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{Id: secretID}.Build())
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
	})

	It("deletes a tenant with domains configured", func(ctx context.Context) {
		getOrCreateTenantDefaultNetworkClassFixture(ctx)
		name := fmt.Sprintf("test-%s", uuid.New())
		id := createTenant(ctx, tenantsClient, name)
		virtualNetworksClient := privatev1.NewVirtualNetworksClient(tool.InternalView().AdminConn())
		subnetsClient := privatev1.NewSubnetsClient(tool.InternalView().AdminConn())
		securityGroupsClient := privatev1.NewSecurityGroupsClient(tool.InternalView().AdminConn())

		By("Waiting for the tenant to sync")
		waitForTenantSynced(ctx, tenantsClient, id)
		By("Simulating operator readiness for the tenant's default networking")
		setTenantDefaultNetworkingResourcesReady(ctx, name, virtualNetworksClient, subnetsClient, securityGroupsClient)
		By("Waiting for the tenant's default networking readiness condition")
		waitForTenantDefaultNetworkingReady(ctx, tenantsClient, id)

		By("Recording the automatically created root project")
		rootProjectFilter := fmt.Sprintf("this.metadata.tenant == %q && this.metadata.name == ''", name)
		var rootProjectID string
		Eventually(func(g Gomega) {
			response, err := projectsClient.List(ctx, privatev1.ProjectsListRequest_builder{
				Filter: &rootProjectFilter,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(response.GetItems()).To(HaveLen(1))
			rootProjectID = response.GetItems()[0].GetId()
		}, time.Minute, time.Second).Should(Succeed())

		DeferCleanup(func(cleanupCtx context.Context) {
			getResponse, err := tenantsClient.Get(cleanupCtx, privatev1.TenantsGetRequest_builder{
				Id: id,
			}.Build())
			if grpcstatus.Code(err) == grpccodes.NotFound {
				return
			}
			Expect(err).ToNot(HaveOccurred())
			tenant := getResponse.GetObject()
			if len(tenant.GetSpec().GetDomains()) > 0 {
				tenant.GetSpec().SetDomains(nil)
				_, err = tenantsClient.Update(cleanupCtx, privatev1.TenantsUpdateRequest_builder{
					Object: tenant,
					UpdateMask: &fieldmaskpb.FieldMask{
						Paths: []string{"spec.domains"},
					},
					Lock: true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			}
			projects, err := projectsClient.List(cleanupCtx, privatev1.ProjectsListRequest_builder{
				Filter: &rootProjectFilter,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			for _, project := range projects.GetItems() {
				if project.GetMetadata().HasDeletionTimestamp() {
					_, err = projectsClient.Signal(cleanupCtx, privatev1.ProjectsSignalRequest_builder{
						Id: project.GetId(),
					}.Build())
					if grpcstatus.Code(err) != grpccodes.NotFound {
						Expect(err).ToNot(HaveOccurred())
					}
				}
			}
			deleteTenant(cleanupCtx, tenantsClient, projectsClient, id, name)
		})

		By("Setting a unique tenant domain")
		domain := fmt.Sprintf("domain-%s.example.com", uuid.New())
		getResponse, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())
		tenant := getResponse.GetObject()
		tenant.GetSpec().SetDomains([]string{domain})
		updateResponse, err := tenantsClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
			Object: tenant,
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"spec.domains"},
			},
			Lock: true,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updateResponse.GetObject().GetSpec().GetDomains()).To(Equal([]string{domain}))

		By("Deleting the tenant while its domain is attached")
		_, err = tenantsClient.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: id}.Build())
		Expect(err).ToNot(HaveOccurred())
		_, err = tenantsClient.Signal(ctx, privatev1.TenantsSignalRequest_builder{Id: id}.Build())
		if grpcstatus.Code(err) != grpccodes.NotFound {
			Expect(err).ToNot(HaveOccurred())
		}

		By("Waiting for the root project and tenant to be fully removed")
		Eventually(func(g Gomega) {
			_, tenantErr := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
			g.Expect(tenantErr).To(HaveOccurred())
			tenantStatus, tenantNotFound := grpcstatus.FromError(tenantErr)
			g.Expect(tenantNotFound).To(BeTrue())
			g.Expect(tenantStatus.Code()).To(Equal(grpccodes.NotFound))

			_, projectErr := projectsClient.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: rootProjectID}.Build())
			g.Expect(projectErr).To(HaveOccurred())
			projectStatus, projectNotFound := grpcstatus.FromError(projectErr)
			g.Expect(projectNotFound).To(BeTrue())
			g.Expect(projectStatus.Code()).To(Equal(grpccodes.NotFound))
		}, 2*time.Minute, time.Second).Should(Succeed())
	})

	It("Break-glass auth and RBAC", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, tenantsClient, name)

		By("Waiting for the break-glass user's RoleBinding to sync to Keycloak")
		admin := tool.InternalView().AdminConn()
		bindings := privatev1.NewRoleBindingsClient(admin)
		users := privatev1.NewUsersClient(admin)
		binding := waitForBreakGlassRoleBinding(ctx, tenantsClient, bindings, users, name, id)
		userID := binding.GetSpec().GetUsers()[0].GetId()

		By("Waiting for the break-glass role binding to be READY with the user synced")
		Eventually(func(g Gomega) {
			current, err := bindings.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: binding.GetId()}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(current.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.RoleBindingState_ROLE_BINDING_STATE_READY),
			)

			syncedUserIDs := make([]string, 0, len(current.GetObject().GetStatus().GetUsers()))
			for _, syncedUser := range current.GetObject().GetStatus().GetUsers() {
				syncedUserIDs = append(syncedUserIDs, syncedUser.GetId())
			}
			g.Expect(syncedUserIDs).To(ContainElement(userID))
		}, time.Minute, time.Second).Should(Succeed())

		By("Logging in as break-glass user")
		bgConn, _ := loginAsBreakGlass(ctx, tenantsClient, name, id)

		By("Verifying the existing Keycloak grant still enables tenant identity provider access")
		_, err := publicv1.NewIdentityProvidersClient(bgConn).List(ctx, &publicv1.IdentityProvidersListRequest{})
		Expect(err).NotTo(HaveOccurred())

		By("Verifying break-glass user cannot list orgs on private API")
		bgPrivateClient := privatev1.NewTenantsClient(bgConn)
		_, err = bgPrivateClient.List(ctx, privatev1.TenantsListRequest_builder{}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))

		By("Provisioning another tenant while the first tenant still has its binding")
		secondName := fmt.Sprintf("test-%s", uuid.New())
		secondID := createTenant(ctx, tenantsClient, secondName)
		waitForTenantSynced(ctx, tenantsClient, secondID)
		secondBinding := findBreakGlassRoleBinding(ctx, bindings, secondName)
		Expect(secondBinding.GetMetadata().GetName()).NotTo(Equal(binding.GetMetadata().GetName()))

		By("Verifying tenant deletion archives the binding and User")
		deleteTenant(ctx, tenantsClient, projectsClient, id, name)
		_, err = bindings.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: binding.GetId()}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
		_, err = users.Get(ctx, privatev1.UsersGetRequest_builder{Id: userID}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
		_, err = bindings.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: secondBinding.GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
	})

	It("binds the global IdP manager role to the system break-glass user", func(ctx context.Context) {
		By("Waiting for the built-in system tenant to reach SYNCED state")
		var breakGlassUserID string
		Eventually(func(g Gomega) {
			response, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
				Id: auth.SystemTenant,
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(response.GetObject().GetStatus().GetState()).To(
				Equal(privatev1.TenantState_TENANT_STATE_SYNCED),
			)
			breakGlassUserID = response.GetObject().GetStatus().GetBreakGlassUserId()
			g.Expect(breakGlassUserID).ToNot(BeEmpty())
		}, time.Minute, time.Second).Should(Succeed())

		By("Verifying the system break-glass user has a cloud-provider IdP manager RoleBinding")
		Eventually(func(g Gomega) {
			admin := tool.InternalView().AdminConn()
			bindings := privatev1.NewRoleBindingsClient(admin)
			users := privatev1.NewUsersClient(admin)
			filter := fmt.Sprintf("this.metadata.tenant == %q", auth.SystemTenant)
			response, err := bindings.List(ctx, privatev1.RoleBindingsListRequest_builder{Filter: &filter}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			var matches []*privatev1.RoleBinding
			for _, binding := range response.GetItems() {
				role := binding.GetSpec().GetRole()
				if role.GetName() != auth.CloudProviderIDPManagerRole || role.GetTenant() != auth.SharedTenant ||
					len(binding.GetSpec().GetUsers()) != 1 {
					continue
				}
				userResponse, getErr := users.Get(ctx, privatev1.UsersGetRequest_builder{
					Id: binding.GetSpec().GetUsers()[0].GetId(),
				}.Build())
				g.Expect(getErr).ToNot(HaveOccurred())
				if userResponse.GetObject().GetStatus().GetKeycloakUserId() == breakGlassUserID {
					matches = append(matches, binding)
				}
			}
			g.Expect(matches).To(HaveLen(1))
		}, time.Minute, time.Second).Should(Succeed())
	})

	It("Persists the break-glass credentials as a Secret", func(ctx context.Context) {
		// breakGlassSecretName mirrors the unexported constant in the tenant reconciler.
		const breakGlassSecretName = "break-glass-credentials"

		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, tenantsClient, name)

		By("Waiting for tenant to reach SYNCED state")
		waitForTenantSynced(ctx, tenantsClient, id)

		By("Verifying the break-glass credentials secret reference is recorded on the spec")
		getResponse, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
			Id: id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		object := getResponse.GetObject()

		ref := object.GetSpec().GetBreakGlassCredentialsSecret()
		Expect(ref).ToNot(BeNil(), "spec.break_glass_credentials_secret should be set after sync")
		Expect(ref.GetId()).ToNot(BeEmpty())
		Expect(ref.GetName()).To(Equal(breakGlassSecretName))

		By("Verifying inline break-glass credentials are not present in status")
		Expect(object.GetStatus().GetBreakGlassUserId()).ToNot(BeEmpty())

		By("Fetching the referenced secret and verifying it contains the password")
		secretsClient := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
		secretResponse, err := secretsClient.Get(ctx, privatev1.SecretsGetRequest_builder{
			Id: ref.GetId(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		data := secretResponse.GetObject().GetData()
		Expect(data).To(HaveKey("username"))
		Expect(data).To(HaveKey("password"))
		Expect(string(data["username"])).To(Equal(fmt.Sprintf("%s-osac-break-glass", name)))

		By("Verifying the persisted password authenticates as the break-glass user")
		// The credential is created temporary, so the UPDATE_PASSWORD required action must be
		// cleared before the stored password can be used to obtain a token.
		code, _, err := tool.KeycloakAdminRequest(ctx, http.MethodPut,
			fmt.Sprintf("/users/%s", object.GetStatus().GetBreakGlassUserId()),
			map[string]any{
				"requiredActions": []string{},
			})
		Expect(err).ToNot(HaveOccurred())
		Expect(code).To(Equal(http.StatusNoContent))

		tokenSource, err := tool.makeKeycloakTokenSource(ctx, string(data["username"]), string(data["password"]))
		Expect(err).ToNot(HaveOccurred())

		// Obtaining an access token from the OIDC password flow proves the persisted password
		// authenticates as the break-glass user. We deliberately do not exercise a downstream gRPC
		// call here: that would assert the break-glass user's API authorization, which is out of
		// scope for this test (and covered separately by the break-glass JWT/role specs).
		token, err := tokenSource.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(token.Access).ToNot(BeEmpty())
	})

	It("Duplicate tenant name fails", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, tenantsClient, name)
		waitForTenantSynced(ctx, tenantsClient, id)

		By("Attempting to create another tenant with the same name")
		_, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: name,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.AlreadyExists))
	})

	It("Rename tenant is rejected", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, tenantsClient, name)

		By("Waiting for tenant to reach SYNCED with finalizer")
		waitForTenantSyncedWithFinalizers(ctx, tenantsClient, id)

		By("Attempting to rename the tenant")
		newName := fmt.Sprintf("renamed-%s", uuid.New())
		_, err := tenantsClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
			Object: privatev1.Tenant_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Name: newName,
				}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{
				Paths: []string{"metadata.name"},
			},
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
	})

	It("Whole-object update that omits finalizers is rejected as a conflict", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, tenantsClient, name)

		By("Waiting for tenant to reach SYNCED with finalizer")
		waitForTenantSyncedWithFinalizers(ctx, tenantsClient, id)

		By("Attempting a whole-object update that carries no finalizers and no version")
		_, err := tenantsClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
			Object: privatev1.Tenant_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Name: name,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Aborted))

		By("Verifying that the stored finalizers are untouched")
		getResponse, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
			Id: id,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResponse.GetObject().GetMetadata().GetFinalizers()).To(
			ContainElements(finalizers.TenantLifecycle, finalizers.TenantOnboarding),
		)
	})
})

var _ = Describe("Protected Secret offboarding", Label("area:core"), func() {
	It("removes the retiring tenant's protected project and Vault data", func(ctx context.Context) {
		admin := tool.InternalView().AdminConn()
		tenants := privatev1.NewTenantsClient(admin)
		projects := privatev1.NewProjectsClient(admin)
		secrets := privatev1.NewSecretsClient(admin)
		parent, store := openProtectedOffboardingVault(ctx)

		retiringName := "offboard-" + uuid.New()
		survivingName := "offboard-" + uuid.New()
		retiring := createTenant(ctx, tenants, retiringName)
		surviving := createTenant(ctx, tenants, survivingName)
		waitForTenantSyncedWithFinalizers(ctx, tenants, retiring)
		waitForTenantSyncedWithFinalizers(ctx, tenants, surviving)
		projectPage, err := projects.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.tenant == %q && this.metadata.name == %q", retiringName, auth.SystemProjectName)),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(projectPage.GetItems()).To(HaveLen(1))
		retiringProject := projectPage.GetItems()[0].GetId()

		name := "protected-" + uuid.New()
		seed := func(tenant, project, value string) string {
			GinkgoHelper()
			created, err := secrets.Create(ctx, privatev1.SecretsCreateRequest_builder{
				Object: privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{Tenant: tenant, Project: project, Name: name}.Build(),
					Data:     map[string][]byte{"value": []byte(value)},
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()
			Expect(id).NotTo(BeEmpty())
			DeferCleanup(func(ctx context.Context) {
				_, err := secrets.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: id}.Build())
				Expect(grpcstatus.Code(err)).To(BeElementOf(grpccodes.OK, grpccodes.NotFound))
			})
			return id
		}

		Expect(store.Store(ctx, retiringName, auth.SystemProjectName, name,
			map[string][]byte{"value": []byte("historical fixture")})).To(Succeed())
		retiringSecret := seed(retiringName, auth.SystemProjectName, "retiring fixture")
		survivingSecret := seed(survivingName, auth.SystemProjectName, "surviving fixture")
		globalSecret := seed(auth.SystemTenant, "", "global fixture")
		Expect(store.FetchVersion(ctx, retiringName, auth.SystemProjectName, name)).To(BeNumerically(">=", 2))
		Expect(store.Store(ctx, retiringName, auth.SystemProjectName, "orphan-"+uuid.New(),
			map[string][]byte{"value": []byte("orphan fixture")})).To(Succeed())
		Expect(parent.Logical().ReadWithContext(ctx, "sys/namespaces/"+retiringName)).NotTo(BeNil())

		_, err = tenants.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: retiring}.Build())
		Expect(err).NotTo(HaveOccurred())
		waitForProtectedTenantRemoval(ctx, tenants, parent, retiring, retiringName)
		_, err = projects.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: retiringProject}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
		_, err = secrets.Get(ctx, privatev1.SecretsGetRequest_builder{Id: retiringSecret}.Build())
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
		verifyControl := func(id, value string) {
			saved, err := secrets.Get(ctx, privatev1.SecretsGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(saved.GetObject().GetData()).To(HaveKeyWithValue("value", []byte(value)))
		}
		verifyControl(survivingSecret, "surviving fixture")
		verifyControl(globalSecret, "global fixture")
	})

	It("retains the tenant finalizer through a namespace permission denial", Serial, func(ctx context.Context) {
		policyTokenFile := os.Getenv("FULFILLMENT_IT_OPENBAO_POLICY_TOKEN_FILE")
		if policyTokenFile == "" {
			Skip("requires a disposable OpenBao fixture token with permission to manage the lifecycle policy")
		}
		policyToken, err := os.ReadFile(policyTokenFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(string(policyToken))).NotTo(BeEmpty())
		admin := tool.InternalView().AdminConn()
		tenants := privatev1.NewTenantsClient(admin)
		projects := privatev1.NewProjectsClient(admin)
		parent, store := openProtectedOffboardingVault(ctx)
		policyClient, err := parent.Clone()
		Expect(err).NotTo(HaveOccurred())
		policyClient.SetNamespace(vaultNamespace)
		policyClient.SetToken(strings.TrimSpace(string(policyToken)))

		name := "offboard-denial-" + uuid.New()
		id := createTenant(ctx, tenants, name)
		waitForTenantSyncedWithFinalizers(ctx, tenants, id)
		projectPage, err := projects.List(ctx, privatev1.ProjectsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.tenant == %q", name)),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(projectPage.GetItems()).NotTo(BeEmpty())
		Expect(store.Store(ctx, name, auth.SystemProjectName, "denial-fixture",
			map[string][]byte{"value": []byte("protected fixture")})).To(Succeed())
		namespacePath := "sys/namespaces/" + name
		Expect(parent.Logical().ReadWithContext(ctx, namespacePath)).NotTo(BeNil())
		const policyName = "lifecycle"
		original, err := policyClient.Sys().GetPolicyWithContext(ctx, policyName)
		Expect(err).NotTo(HaveOccurred())
		Expect(original).NotTo(BeEmpty())
		DeferCleanup(func(cleanupCtx context.Context) {
			Expect(policyClient.Sys().PutPolicyWithContext(cleanupCtx, policyName, original)).To(Succeed())
		})
		deny := fmt.Sprintf("\npath %q { capabilities = [\"deny\"] }\n", namespacePath)
		Expect(policyClient.Sys().PutPolicyWithContext(ctx, policyName, original+deny)).To(Succeed())
		deletionStarted := time.Now()
		_, err = tenants.Delete(ctx, privatev1.TenantsDeleteRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			for _, project := range projectPage.GetItems() {
				_, err := projects.Get(ctx, privatev1.ProjectsGetRequest_builder{Id: project.GetId()}.Build())
				g.Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound), "project %s must be removed", project.GetId())
			}
		}, 5*time.Minute, time.Second).Should(Succeed())
		waitForProtectedNamespaceDeleteDenial(ctx, id, deletionStarted)
		Consistently(func(g Gomega) {
			saved, err := tenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
			g.Expect(err).NotTo(HaveOccurred())
			metadata := saved.GetObject().GetMetadata()
			g.Expect(metadata.HasDeletionTimestamp()).To(BeTrue())
			g.Expect(metadata.GetFinalizers()).To(ContainElement(finalizers.TenantLifecycle))
		}, 15*time.Second, time.Second).Should(Succeed())
		Expect(policyClient.Sys().PutPolicyWithContext(ctx, policyName, original)).To(Succeed())
		waitForProtectedTenantRemoval(ctx, tenants, parent, id, name)
	})
})

var _ = Describe("Tenant authorization boundaries", Label("area:core"), func() {
	var (
		ctx    context.Context
		client privatev1.TenantsClient
	)

	BeforeEach(func() {
		ctx = context.Background()
		client = privatev1.NewTenantsClient(tool.InternalView().AdminConn())
	})

	It("Regular user cannot create tenant", func() {
		By("Connecting as regular user to private API")
		userClient := privatev1.NewTenantsClient(tool.InternalView().UserConn())
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Attempting to create tenant %q as regular user", name))
		_, err := userClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: name,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
	})

	It("Anonymous request cannot create tenant", func() {
		By("Connecting anonymously (no token) to private API")
		anonClient := privatev1.NewTenantsClient(tool.InternalView().AnonymousConn())
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Attempting to create tenant %q without authentication", name))
		_, err := anonClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: name,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(SatisfyAny(
			Equal(grpccodes.Unauthenticated),
			Equal(grpccodes.PermissionDenied),
		))
	})

	It("Break-glass from tenant-A cannot access tenant-B", func() {
		By("Creating tenant-A")
		nameA := fmt.Sprintf("test-%s", uuid.New())
		idA := createTenant(ctx, client, nameA)

		By("Creating tenant-B")
		nameB := fmt.Sprintf("test-%s", uuid.New())
		idB := createTenant(ctx, client, nameB)
		waitForTenantSynced(ctx, client, idB)

		By("Logging in as break-glass user for tenant-A")
		bgConnA, _ := loginAsBreakGlass(ctx, client, nameA, idA)

		By("Attempting to access tenant-B using tenant-A's break-glass credentials")
		bgPublicClientA := publicv1.NewTenantsClient(bgConnA)
		_, err := bgPublicClientA.Get(ctx, publicv1.TenantsGetRequest_builder{
			Id: idB,
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(SatisfyAny(
			Equal(grpccodes.PermissionDenied),
			Equal(grpccodes.NotFound),
		))
	})

	It("Break-glass cannot call admin-only APIs", func() {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, client, name)

		By("Logging in as break-glass user")
		bgConn, _ := loginAsBreakGlass(ctx, client, name, id)

		bgPrivateClient := privatev1.NewTenantsClient(bgConn)

		By("Attempting to create a new tenant as break-glass user")
		_, err := bgPrivateClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: fmt.Sprintf("test-%s", uuid.New()),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))

		By("Attempting to delete a tenant as break-glass user")
		_, err = bgPrivateClient.Delete(ctx, privatev1.TenantsDeleteRequest_builder{
			Id: id,
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok = grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
	})

	It("Break-glass JWT contains correct org membership", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, client, name)

		By("Waiting for the break-glass user's RoleBinding to sync to Keycloak")
		admin := tool.InternalView().AdminConn()
		bindings := privatev1.NewRoleBindingsClient(admin)
		users := privatev1.NewUsersClient(admin)
		waitForBreakGlassRoleBinding(ctx, client, bindings, users, name, id)

		By("Logging in as break-glass user")
		_, tokenSource := loginAsBreakGlass(ctx, client, name, id)

		By("Obtaining JWT access token")
		token, err := tokenSource.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(token.Access).ToNot(BeEmpty())

		By("Decoding JWT payload")
		parts := strings.Split(token.Access, ".")
		Expect(parts).To(HaveLen(3))

		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		Expect(err).ToNot(HaveOccurred())

		var claims map[string]any
		Expect(json.Unmarshal(payload, &claims)).To(Succeed())

		By("Verifying 'organization' claim contains the org name")
		orgClaim, ok := claims["organization"]
		Expect(ok).To(BeTrue(), "JWT should contain 'organization' claim")
		orgNames, err := auth.OrganizationNames(orgClaim)
		Expect(err).ToNot(HaveOccurred())
		Expect(orgNames).To(ContainElement(name))

		By("Verifying 'tenant-idp-manager' role in realm_access")
		realmAccess, ok := claims["realm_access"]
		Expect(ok).To(BeTrue(), "JWT should contain 'realm_access' claim")
		ra, ok := realmAccess.(map[string]any)
		Expect(ok).To(BeTrue())
		roles, ok := ra["roles"]
		Expect(ok).To(BeTrue(), "realm_access should contain 'roles'")
		roleList, ok := roles.([]any)
		Expect(ok).To(BeTrue())
		roleStrings := make([]string, len(roleList))
		for i, r := range roleList {
			roleStrings[i], _ = r.(string)
		}
		Expect(roleStrings).To(ContainElement("tenant-idp-manager"))
	})
})

var _ = Describe("Tenant edge cases and resilience", Label("area:core"), func() {
	var (
		tenantsClient  privatev1.TenantsClient
		projectsClient privatev1.ProjectsClient
	)

	BeforeEach(func() {
		tenantsClient = privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		projectsClient = privatev1.NewProjectsClient(tool.InternalView().AdminConn())
	})

	It("Empty name is rejected", func(ctx context.Context) {
		By("Attempting to create tenant with empty name")
		_, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: "",
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
	})

	It("Name with special characters is rejected", func(ctx context.Context) {
		By("Attempting to create tenant with invalid characters")
		invalidNames := []string{
			"test/slash",
			"test org space",
			"test@at-sign",
			"test:colon",
		}
		for _, name := range invalidNames {
			By(fmt.Sprintf("Trying name %q", name))
			_, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
				Object: privatev1.Tenant_builder{
					Metadata: privatev1.Metadata_builder{
						Name: name,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).To(HaveOccurred(), "expected error for name %q", name)
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.InvalidArgument),
				"expected InvalidArgument for name %q, got %v", name, status.Code())
		}
	})

	It("Very long name is rejected", func(ctx context.Context) {
		By("Attempting to create tenant with a 300-character name")
		longName := strings.Repeat("a", 300)
		_, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: longName,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
	})

	It("Re-create after delete is denied because the name remains reserved", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		id := createTenant(ctx, tenantsClient, name)
		waitForTenantSynced(ctx, tenantsClient, id)

		By("Deleting the tenant")
		deleteTenant(ctx, tenantsClient, projectsClient, id, name)

		By("Waiting for tenant to be fully removed")
		Eventually(
			func(g Gomega) {
				_, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			},
			2*time.Minute,
			time.Second,
		).Should(Succeed())

		// The deleted identity is permanent: billing history is not required to reserve the name.
		By("Attempting to re-create a tenant with the same name")
		_, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: name,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(HaveOccurred())
		rejected, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(rejected.Code()).To(Equal(grpccodes.FailedPrecondition))
		details := rejected.Details()
		Expect(details).To(HaveLen(1))
		info, ok := details[0].(*errdetails.ErrorInfo)
		Expect(ok).To(BeTrue())
		Expect(info.GetReason()).To(Equal("TENANT_IDENTITY_RETAINED"))
	})

	It("Delete during sync is handled gracefully", func(ctx context.Context) {
		name := fmt.Sprintf("test-%s", uuid.New())

		By(fmt.Sprintf("Creating tenant %q", name))
		createResponse, err := tenantsClient.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{
					Name: name,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		id := createResponse.GetObject().GetId()

		By("Immediately deleting the tenant before it reaches SYNCED")
		deleteTenant(ctx, tenantsClient, projectsClient, id, name)

		By("Verifying the tenant eventually returns NotFound")
		Eventually(
			func(g Gomega) {
				_, err := tenantsClient.Get(ctx, privatev1.TenantsGetRequest_builder{
					Id: id,
				}.Build())
				g.Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				g.Expect(ok).To(BeTrue())
				g.Expect(status.Code()).To(Equal(grpccodes.NotFound))
			},
			2*time.Minute,
			time.Second,
		).Should(Succeed())

		By("Verifying the tenant is also removed from Keycloak")
		verifyTenantRemovedFromKeycloak(ctx, name)
	})
})

var _ = Describe("Multi-tenant resource isolation", Label("area:core"), func() {
	var (
		tenantsClient      privatev1.TenantsClient
		vnAdminClient      privatev1.VirtualNetworksClient
		networkClassClient privatev1.NetworkClassesClient
	)

	BeforeEach(func(ctx context.Context) {
		tenantsClient = privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		vnAdminClient = privatev1.NewVirtualNetworksClient(tool.InternalView().AdminConn())
		networkClassClient = privatev1.NewNetworkClassesClient(tool.InternalView().AdminConn())

		// The public VirtualNetworks API no longer accepts a network_class, so creation
		// resolves the deployment singleton. Seed one for the duration of each test.
		ncResp, err := sharedNetworkClass(ctx, networkClassClient)
		Expect(err).ToNot(HaveOccurred())
		networkClassID := ncResp.GetObject().GetId()
		waitForNetworkClassReady(ctx, networkClassClient, networkClassID)
		// The NetworkClass is the installer's deployment singleton: the spec never deletes it.
	})

	It("Resources created by tenant-A are not visible to tenant-B", func(ctx context.Context) {
		By("Creating tenant-A")
		nameA := fmt.Sprintf("test-%s", uuid.New())
		idA := createTenant(ctx, tenantsClient, nameA)

		By("Creating tenant-B")
		nameB := fmt.Sprintf("test-%s", uuid.New())
		idB := createTenant(ctx, tenantsClient, nameB)

		By("Logging in as break-glass user for tenant-A")
		_, tokenSourceA := loginAsBreakGlass(ctx, tenantsClient, nameA, idA)
		extConnA, err := tool.makeGrpcConn(externalServiceAddr, tokenSourceA)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { _ = extConnA.Close() })

		By("Logging in as break-glass user for tenant-B")
		_, tokenSourceB := loginAsBreakGlass(ctx, tenantsClient, nameB, idB)
		extConnB, err := tool.makeGrpcConn(externalServiceAddr, tokenSourceB)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { _ = extConnB.Close() })

		By("Tenant-A creates a VirtualNetwork via the public API")
		vnClientA := publicv1.NewVirtualNetworksClient(extConnA)
		ipv4Cidr := "10.200.0.0/16"
		createResp, err := vnClientA.Create(ctx, publicv1.VirtualNetworksCreateRequest_builder{
			Object: publicv1.VirtualNetwork_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("vn-%s", uuid.New()),
				}.Build(),
				Spec: publicv1.VirtualNetworkSpec_builder{
					Ipv4Cidr: &ipv4Cidr,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		vnId := createResp.GetObject().GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteAndWaitForNotFound(
				func() error {
					_, err := vnAdminClient.Delete(cleanupCtx, privatev1.VirtualNetworksDeleteRequest_builder{Id: vnId}.Build())
					return err
				},
				func() error {
					_, err := vnAdminClient.Get(cleanupCtx, privatev1.VirtualNetworksGetRequest_builder{Id: vnId}.Build())
					return err
				},
			)
		})

		By("Verifying tenant-A can see their own VirtualNetwork")
		getResp, err := vnClientA.Get(ctx, publicv1.VirtualNetworksGetRequest_builder{
			Id: vnId,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResp.GetObject().GetId()).To(Equal(vnId))

		By("Verifying tenant-B cannot see tenant-A's VirtualNetwork via List")
		vnClientB := publicv1.NewVirtualNetworksClient(extConnB)
		listLimit := int32(1000)
		listResp, err := vnClientB.List(ctx, publicv1.VirtualNetworksListRequest_builder{
			Limit: &listLimit,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		for _, item := range listResp.GetItems() {
			Expect(item.GetId()).ToNot(Equal(vnId),
				"tenant-B should not see tenant-A's VirtualNetwork in list")
		}

		By("Verifying tenant-B cannot Get tenant-A's VirtualNetwork by ID")
		_, err = vnClientB.Get(ctx, publicv1.VirtualNetworksGetRequest_builder{
			Id: vnId,
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.NotFound))
	})

	It("Tenant-B cannot delete tenant-A's resources", func(ctx context.Context) {
		By("Creating tenant-A and tenant-B")
		nameA := fmt.Sprintf("test-%s", uuid.New())
		idA := createTenant(ctx, tenantsClient, nameA)
		nameB := fmt.Sprintf("test-%s", uuid.New())
		idB := createTenant(ctx, tenantsClient, nameB)

		By("Logging in as break-glass users")
		_, tokenSourceA := loginAsBreakGlass(ctx, tenantsClient, nameA, idA)
		extConnA, err := tool.makeGrpcConn(externalServiceAddr, tokenSourceA)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { _ = extConnA.Close() })

		_, tokenSourceB := loginAsBreakGlass(ctx, tenantsClient, nameB, idB)
		extConnB, err := tool.makeGrpcConn(externalServiceAddr, tokenSourceB)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { _ = extConnB.Close() })

		By("Tenant-A creates a VirtualNetwork")
		vnClientA := publicv1.NewVirtualNetworksClient(extConnA)
		ipv4Cidr := "10.201.0.0/16"
		createResp, err := vnClientA.Create(ctx, publicv1.VirtualNetworksCreateRequest_builder{
			Object: publicv1.VirtualNetwork_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("vn-%s", uuid.New()),
				}.Build(),
				Spec: publicv1.VirtualNetworkSpec_builder{
					Ipv4Cidr: &ipv4Cidr,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		vnId := createResp.GetObject().GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteAndWaitForNotFound(
				func() error {
					_, err := vnAdminClient.Delete(cleanupCtx, privatev1.VirtualNetworksDeleteRequest_builder{Id: vnId}.Build())
					return err
				},
				func() error {
					_, err := vnAdminClient.Get(cleanupCtx, privatev1.VirtualNetworksGetRequest_builder{Id: vnId}.Build())
					return err
				},
			)
		})

		By("Verifying tenant-B cannot delete tenant-A's VirtualNetwork")
		vnClientB := publicv1.NewVirtualNetworksClient(extConnB)
		_, err = vnClientB.Delete(ctx, publicv1.VirtualNetworksDeleteRequest_builder{
			Id: vnId,
		}.Build())
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.NotFound))

		By("Verifying tenant-A's VirtualNetwork still exists")
		getResp, err := vnClientA.Get(ctx, publicv1.VirtualNetworksGetRequest_builder{
			Id: vnId,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(getResp.GetObject().GetId()).To(Equal(vnId))
	})

	It("Each tenant sees only their own resources in List", func(ctx context.Context) {
		By("Creating tenant-A and tenant-B")
		nameA := fmt.Sprintf("test-%s", uuid.New())
		idA := createTenant(ctx, tenantsClient, nameA)
		nameB := fmt.Sprintf("test-%s", uuid.New())
		idB := createTenant(ctx, tenantsClient, nameB)

		By("Logging in as break-glass users")
		_, tokenSourceA := loginAsBreakGlass(ctx, tenantsClient, nameA, idA)
		extConnA, err := tool.makeGrpcConn(externalServiceAddr, tokenSourceA)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { _ = extConnA.Close() })

		_, tokenSourceB := loginAsBreakGlass(ctx, tenantsClient, nameB, idB)
		extConnB, err := tool.makeGrpcConn(externalServiceAddr, tokenSourceB)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { _ = extConnB.Close() })

		By("Tenant-A creates a VirtualNetwork")
		vnClientA := publicv1.NewVirtualNetworksClient(extConnA)
		ipv4CidrA := "10.210.0.0/16"
		createRespA, err := vnClientA.Create(ctx, publicv1.VirtualNetworksCreateRequest_builder{
			Object: publicv1.VirtualNetwork_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("vn-a-%s", uuid.New()),
				}.Build(),
				Spec: publicv1.VirtualNetworkSpec_builder{
					Ipv4Cidr: &ipv4CidrA,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		vnIdA := createRespA.GetObject().GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteAndWaitForNotFound(
				func() error {
					_, err := vnAdminClient.Delete(cleanupCtx, privatev1.VirtualNetworksDeleteRequest_builder{Id: vnIdA}.Build())
					return err
				},
				func() error {
					_, err := vnAdminClient.Get(cleanupCtx, privatev1.VirtualNetworksGetRequest_builder{Id: vnIdA}.Build())
					return err
				},
			)
		})

		By("Tenant-B creates a VirtualNetwork")
		vnClientB := publicv1.NewVirtualNetworksClient(extConnB)
		ipv4CidrB := "10.211.0.0/16"
		createRespB, err := vnClientB.Create(ctx, publicv1.VirtualNetworksCreateRequest_builder{
			Object: publicv1.VirtualNetwork_builder{
				Metadata: publicv1.Metadata_builder{
					Name: fmt.Sprintf("vn-b-%s", uuid.New()),
				}.Build(),
				Spec: publicv1.VirtualNetworkSpec_builder{
					Ipv4Cidr: &ipv4CidrB,
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		vnIdB := createRespB.GetObject().GetId()
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteAndWaitForNotFound(
				func() error {
					_, err := vnAdminClient.Delete(cleanupCtx, privatev1.VirtualNetworksDeleteRequest_builder{Id: vnIdB}.Build())
					return err
				},
				func() error {
					_, err := vnAdminClient.Get(cleanupCtx, privatev1.VirtualNetworksGetRequest_builder{Id: vnIdB}.Build())
					return err
				},
			)
		})

		By("Verifying tenant-A's List contains only their network")
		listLimit := int32(1000)
		listRespA, err := vnClientA.List(ctx, publicv1.VirtualNetworksListRequest_builder{
			Limit: &listLimit,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		idsA := make([]string, len(listRespA.GetItems()))
		for i, item := range listRespA.GetItems() {
			idsA[i] = item.GetId()
		}
		Expect(idsA).To(ContainElement(vnIdA))
		Expect(idsA).ToNot(ContainElement(vnIdB))

		By("Verifying tenant-B's List contains only their network")
		listRespB, err := vnClientB.List(ctx, publicv1.VirtualNetworksListRequest_builder{
			Limit: &listLimit,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		idsB := make([]string, len(listRespB.GetItems()))
		for i, item := range listRespB.GetItems() {
			idsB[i] = item.GetId()
		}
		Expect(idsB).To(ContainElement(vnIdB))
		Expect(idsB).ToNot(ContainElement(vnIdA))
	})
})
