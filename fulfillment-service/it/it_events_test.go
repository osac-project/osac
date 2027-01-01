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
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func startPublicEventsWatch(
	ctx context.Context,
	client publicv1.EventsClient,
) (context.Context, <-chan *publicv1.Event, <-chan error) {
	GinkgoHelper()

	watchCtx, cancelWatch := context.WithCancel(ctx)
	watch, err := client.Watch(watchCtx, publicv1.EventsWatchRequest_builder{}.Build())
	Expect(err).NotTo(HaveOccurred())
	events := make(chan *publicv1.Event, 32)
	watchErrors := make(chan error, 1)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for {
			response, recvErr := watch.Recv()
			if recvErr != nil {
				if watchCtx.Err() == nil {
					watchErrors <- recvErr
				}
				return
			}
			select {
			case events <- response.GetEvent():
			case <-watchCtx.Done():
				return
			}
		}
	}()
	DeferCleanup(func() {
		cancelWatch()
		<-watchDone
	})

	return watchCtx, events, watchErrors
}

var _ = Describe("Events Watch protected Secret visibility", Label("secrets", "area:core"), func() {
	It("suppresses protected events and delivers visible controls in order", func(ctx context.Context) {
		tenantName := "watch-" + uuid.New()[24:]
		username := "watch-" + uuid.New()[24:]
		userPayload := map[string]any{
			"username":      username,
			"enabled":       true,
			"email":         username + "@test.local",
			"emailVerified": true,
			"firstName":     username,
			"lastName":      "Test",
			"credentials": []map[string]any{{
				"type":      "password",
				"value":     usersPassword,
				"temporary": false,
			}},
		}
		code, body, err := tool.KeycloakAdminRequest(ctx, http.MethodPost, "/users", userPayload)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(http.StatusCreated), string(body))

		keycloakUserID, err := tool.keycloakUserID(ctx, username)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(cleanupCtx context.Context) {
			status, _, deleteErr := tool.KeycloakAdminRequest(
				cleanupCtx, http.MethodDelete, "/users/"+keycloakUserID, nil,
			)
			Expect(deleteErr).NotTo(HaveOccurred())
			Expect(status).To(Or(Equal(http.StatusNoContent), Equal(http.StatusNotFound)))
		})
		readyUserID, err := tool.keycloakEnsureUserReady(ctx, username)
		Expect(err).NotTo(HaveOccurred())
		Expect(readyUserID).To(Equal(keycloakUserID))
		Expect(tool.ensureUserInOrg(ctx, username, tenantName)).To(Succeed())

		tokenSource, err := tool.makeKeycloakTokenSource(ctx, username, usersPassword)
		Expect(err).NotTo(HaveOccurred())
		conn, err := tool.makeGrpcConn(externalServiceAddr, tokenSource)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = conn.Close() })

		adminConn := tool.InternalView().AdminConn()
		tenantAdmin := privatev1.NewTenantsClient(adminConn)
		projectsAdmin := privatev1.NewProjectsClient(adminConn)
		secretsAdmin := privatev1.NewSecretsClient(adminConn)
		publicSecrets := publicv1.NewSecretsClient(conn)

		By("confirming the unique tenant has not been onboarded")
		tenantFilter := fmt.Sprintf("this.metadata.name == %q", tenantName)
		tenants, err := tenantAdmin.List(ctx, privatev1.TenantsListRequest_builder{
			Filter: &tenantFilter,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(tenants.GetTotal()).To(BeZero())

		By("starting an authenticated Watch before creating the tenant")
		_, events, watchErrors := startPublicEventsWatch(
			ctx, publicv1.NewEventsClient(conn))
		// Let the deployed handler establish its subscription while this unique tenant's topic is still absent.
		select {
		case watchErr := <-watchErrors:
			Fail(fmt.Sprintf("Watch ended before tenant onboarding: %v", watchErr))
		case <-time.After(time.Second):
		}

		By("creating the tenant after Watch is active")
		createdTenant, err := tenantAdmin.Create(ctx, privatev1.TenantsCreateRequest_builder{
			Object: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{Name: tenantName}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		tenantID := createdTenant.GetObject().GetId()
		secretIDs := make([]string, 0, 3)
		DeferCleanup(func(cleanupCtx context.Context) {
			for _, id := range secretIDs {
				_, deleteErr := secretsAdmin.Delete(cleanupCtx, privatev1.SecretsDeleteRequest_builder{Id: id}.Build())
				if !isGRPCCode(deleteErr, grpccodes.NotFound) {
					Expect(deleteErr).NotTo(HaveOccurred())
				}
			}
			deleteTenant(cleanupCtx, tenantAdmin, projectsAdmin, tenantID, tenantName)
			verifyTenantRemovedFromKeycloak(cleanupCtx, tenantName)
		})

		By("waiting for the tenant and its reserved system project to become active")
		waitForTenantSynced(ctx, tenantAdmin, tenantID)
		var systemProjectID string
		systemProjectFilter := fmt.Sprintf(
			"this.metadata.tenant == %q && this.metadata.name == %q && this.metadata.project == \"\"",
			tenantName, auth.SystemProjectName,
		)
		Eventually(ctx, func(g Gomega) {
			projects, listErr := projectsAdmin.List(ctx, privatev1.ProjectsListRequest_builder{
				Filter: &systemProjectFilter,
			}.Build())
			g.Expect(listErr).NotTo(HaveOccurred())
			g.Expect(projects.GetTotal()).To(Equal(int32(1)))
			g.Expect(projects.GetItems()).To(HaveLen(1))
			systemProjectID = projects.GetItems()[0].GetId()
			g.Expect(systemProjectID).NotTo(BeEmpty())
			g.Expect(projects.GetItems()[0].GetStatus().GetState()).To(
				Equal(privatev1.ProjectState_PROJECT_STATE_ACTIVE),
			)
		}, time.Minute, time.Second).Should(Succeed())

		By("creating, updating, and deleting a Secret in the reserved project")
		protectedSecretName := "watch-protected-" + uuid.New()[24:]
		protectedSecret, err := secretsAdmin.Create(ctx, privatev1.SecretsCreateRequest_builder{
			Object: privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{
					Name: protectedSecretName, Tenant: tenantName, Project: auth.SystemProjectName,
				}.Build(),
				Data: map[string][]byte{"value": []byte("protected-watch-value")},
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		protectedSecretID := protectedSecret.GetObject().GetId()
		secretIDs = append(secretIDs, protectedSecretID)
		_, err = secretsAdmin.Update(ctx, privatev1.SecretsUpdateRequest_builder{
			Object: privatev1.Secret_builder{
				Id:   protectedSecretID,
				Data: map[string][]byte{"value": []byte("updated-protected-watch-value")},
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data.value"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = secretsAdmin.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: protectedSecretID}.Build())
		Expect(err).NotTo(HaveOccurred())

		By("creating and deleting a built-in system-tenant Secret as a negative control")
		globalSecretName := "watch-global-" + uuid.New()[24:]
		globalSecret, err := secretsAdmin.Create(ctx, privatev1.SecretsCreateRequest_builder{
			Object: privatev1.Secret_builder{
				Metadata: privatev1.Metadata_builder{Name: globalSecretName, Tenant: auth.SystemTenant}.Build(),
				Data:     map[string][]byte{"value": []byte("global-watch-value")},
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		globalSecretID := globalSecret.GetObject().GetId()
		secretIDs = append(secretIDs, globalSecretID)
		_, err = secretsAdmin.Delete(ctx, privatev1.SecretsDeleteRequest_builder{Id: globalSecretID}.Build())
		Expect(err).NotTo(HaveOccurred())

		By("publishing visible resources with protected and ordinary ID-only Secret references")
		templatesAdmin := privatev1.NewClusterTemplatesClient(adminConn)
		referenceEvents := map[string]struct {
			secretID  string
			protected bool
		}{}
		for _, project := range []string{auth.SystemProjectName, ""} {
			secret := createComputeInstanceSSHKeySecretFixture(ctx, tenantName, project, "watch-key-"+uuid.New()[24:])
			name := "watch-template-" + uuid.New()[24:]
			created, err := templatesAdmin.Create(ctx, privatev1.ClusterTemplatesCreateRequest_builder{
				Object: privatev1.ClusterTemplate_builder{
					Id: name, Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenantName}.Build(),
				}.Build(),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			id := created.GetObject().GetId()
			DeferCleanup(func(cleanupCtx context.Context) {
				_, deleteErr := templatesAdmin.Delete(cleanupCtx, privatev1.ClusterTemplatesDeleteRequest_builder{Id: id}.Build())
				if !isGRPCCode(deleteErr, grpccodes.NotFound) {
					Expect(deleteErr).NotTo(HaveOccurred())
				}
			})
			seedWatchTemplateIDOnlyReference(ctx, tenantName, id, secret.GetId())
			stored, err := templatesAdmin.Get(ctx, privatev1.ClusterTemplatesGetRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
			storedRef := stored.GetObject().GetSpecDefaults().GetSshKey()
			Expect(storedRef.GetId()).To(Equal(secret.GetId()))
			Expect(storedRef.GetName()).To(BeEmpty())
			Expect(storedRef.GetProject()).To(BeEmpty())
			Expect(storedRef.GetTenant()).To(BeEmpty())
			referenceEvents[id] = struct {
				secretID  string
				protected bool
			}{secretID: secret.GetId(), protected: project == auth.SystemProjectName}
		}

		By("publishing a visible root Project event and public Secret controls")
		controlProjectName := "watch-control-" + uuid.New()[24:]
		controlProject, err := projectsAdmin.Create(ctx, privatev1.ProjectsCreateRequest_builder{
			Object: privatev1.Project_builder{
				Metadata: privatev1.Metadata_builder{Name: controlProjectName, Tenant: tenantName}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		controlProjectID := controlProject.GetObject().GetId()

		visibleSecretName := "watch-control-" + uuid.New()[24:]
		visibleSecret, err := publicSecrets.Create(ctx, publicv1.SecretsCreateRequest_builder{
			Object: publicv1.Secret_builder{
				Metadata: publicv1.Metadata_builder{Name: visibleSecretName}.Build(),
				Data:     map[string][]byte{"value": []byte("visible-watch-value")},
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		visibleSecretID := visibleSecret.GetObject().GetId()
		secretIDs = append(secretIDs, visibleSecretID)
		_, err = publicSecrets.Update(ctx, publicv1.SecretsUpdateRequest_builder{
			Object: publicv1.Secret_builder{
				Id:   visibleSecretID,
				Data: map[string][]byte{"value": []byte("updated-visible-watch-value")},
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"data.value"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = publicSecrets.Delete(ctx, publicv1.SecretsDeleteRequest_builder{Id: visibleSecretID}.Build())
		Expect(err).NotTo(HaveOccurred())
		lastVisibleOperation := time.Now()

		By("receiving the visible controls in broker order within 30 seconds")
		controls := []struct {
			id        string
			kind      string
			eventType publicv1.EventType
		}{
			{id: controlProjectID, kind: "project", eventType: publicv1.EventType_EVENT_TYPE_OBJECT_CREATED},
			{id: visibleSecretID, kind: "secret", eventType: publicv1.EventType_EVENT_TYPE_OBJECT_CREATED},
			{id: visibleSecretID, kind: "secret", eventType: publicv1.EventType_EVENT_TYPE_OBJECT_UPDATED},
			// Deletion first emits an update carrying the deletion timestamp, then the final delete event.
			{id: visibleSecretID, kind: "secret", eventType: publicv1.EventType_EVENT_TYPE_OBJECT_UPDATED},
			{id: visibleSecretID, kind: "secret", eventType: publicv1.EventType_EVENT_TYPE_OBJECT_DELETED},
		}
		deadline := time.NewTimer(time.Until(lastVisibleOperation.Add(30 * time.Second)))
		defer deadline.Stop()
		controlIndex := 0
		for controlIndex < len(controls) || len(referenceEvents) > 0 {
			select {
			case event := <-events:
				Expect(event).NotTo(BeNil())
				assertWatchEventDoesNotExposeProtectedSecret(
					event, tenantName, systemProjectID, auth.SystemProjectName,
					protectedSecretID, protectedSecretName, globalSecretID, globalSecretName,
				)
				if template := event.GetClusterTemplate(); template != nil &&
					event.GetType() == publicv1.EventType_EVENT_TYPE_OBJECT_UPDATED {
					if expected, ok := referenceEvents[template.GetId()]; ok {
						ref := template.GetSpecDefaults().GetSshKey()
						Expect(ref).NotTo(BeNil())
						if expected.protected {
							Expect(ref.GetId()).To(BeEmpty())
							Expect(ref.GetName()).To(BeEmpty())
							Expect(ref.GetProject()).To(BeEmpty())
							Expect(ref.GetTenant()).To(BeEmpty())
						} else {
							Expect(ref.GetId()).To(Equal(expected.secretID))
						}
						delete(referenceEvents, template.GetId())
					}
				}
				if controlIndex < len(controls) {
					if watchEventMatches(event, controls[controlIndex].id, controls[controlIndex].kind) {
						Expect(event.GetType()).To(Equal(controls[controlIndex].eventType))
						controlIndex++
						continue
					}
					for _, later := range controls[controlIndex+1:] {
						Expect(watchEventMatches(event, later.id, later.kind)).To(BeFalse(),
							"visible Watch controls arrived out of broker order")
					}
				}
			case watchErr := <-watchErrors:
				Fail(fmt.Sprintf("Watch ended before visible controls arrived: %v", watchErr))
			case <-deadline.C:
				Fail(fmt.Sprintf("Watch controls did not arrive within 30 seconds; controls %d/%d, reference events remaining %d",
					controlIndex, len(controls), len(referenceEvents)))
			}
		}

		By("allowing earlier protected operations to drain without exposing their payloads")
		drain := time.NewTimer(2 * time.Second)
		defer drain.Stop()
		for {
			select {
			case event := <-events:
				Expect(event).NotTo(BeNil())
				assertWatchEventDoesNotExposeProtectedSecret(
					event, tenantName, systemProjectID, auth.SystemProjectName,
					protectedSecretID, protectedSecretName, globalSecretID, globalSecretName,
				)
			case watchErr := <-watchErrors:
				Fail(fmt.Sprintf("Watch ended after visible controls arrived: %v", watchErr))
			case <-drain.C:
				return
			}
		}
	})
})

// API writes canonicalize references; this fixture exercises legacy ID-only storage
// through the real database outbox, Kafka publisher, and deployed Watch metadata lookup.
func seedWatchTemplateIDOnlyReference(ctx context.Context, tenant, id, secretID string) {
	GinkgoHelper()
	command := exec.CommandContext(ctx, kubectlCmd, "exec", "-i", "-n", "osac-infra", "deployment/postgres",
		"-c", "server", "--", "psql", "-X", "-U", "postgres", "-d", "osac_service", "-Atq",
		"-v", "ON_ERROR_STOP=1", "-v", "resource_id="+id, "-v", "tenant_name="+tenant, "-v", "secret_id="+secretID)
	command.Stdin = strings.NewReader(`
UPDATE cluster_templates
SET data = jsonb_set(data, '{spec_defaults}',
    jsonb_build_object('ssh_key', jsonb_build_object('id', :'secret_id'::text)))
WHERE id = :'resource_id' AND tenant = :'tenant_name'
RETURNING id;
`)
	output, err := command.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(output))
	Expect(strings.TrimSpace(string(output))).To(Equal(id))
}

func watchEventMatches(event *publicv1.Event, id, kind string) bool {
	switch kind {
	case "project":
		return event.GetProject() != nil && event.GetProject().GetId() == id
	case "secret":
		return event.GetSecret() != nil && event.GetSecret().GetId() == id
	default:
		return false
	}
}

func assertWatchEventDoesNotExposeProtectedSecret(
	event *publicv1.Event,
	tenant, projectID, projectName, protectedSecretID, protectedSecretName, globalSecretID, globalSecretName string,
) {
	GinkgoHelper()
	if watchedProject := event.GetProject(); watchedProject != nil {
		Expect(watchedProject.GetId()).NotTo(Equal(projectID), "reserved system Project ID was exposed in Watch")
		Expect(watchedProject.GetMetadata().GetTenant() == tenant &&
			watchedProject.GetMetadata().GetName() == projectName && watchedProject.GetMetadata().GetProject() == "").To(
			BeFalse(), "reserved system Project was exposed in Watch",
		)
	}
	if watchedSecret := event.GetSecret(); watchedSecret != nil {
		Expect(watchedSecret.GetId()).NotTo(BeElementOf(protectedSecretID, globalSecretID),
			"protected Secret ID was exposed in Watch")
		Expect(watchedSecret.GetMetadata().GetName()).NotTo(BeElementOf(protectedSecretName, globalSecretName),
			"protected Secret name was exposed in Watch")
		Expect(watchedSecret.GetMetadata().GetTenant() == auth.SystemTenant ||
			(watchedSecret.GetMetadata().GetTenant() == tenant &&
				watchedSecret.GetMetadata().GetProject() == projectName)).To(
			BeFalse(), "protected Secret scope was exposed in Watch",
		)
		for _, value := range watchedSecret.GetData() {
			Expect(string(value)).NotTo(ContainSubstring("protected-watch-value"),
				"protected Secret data was exposed in Watch")
			Expect(string(value)).NotTo(ContainSubstring("global-watch-value"),
				"global Secret data was exposed in Watch")
		}
	}
}
