/*
Copyright (c) 2026 Red Hat Inc.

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

package it

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	kuberneteslabels "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Protected tenant system Secrets", Label("secrets", "ssh-keys", "area:core"), func() {
	It("isolates same-name keys and resolves the consuming tenant's key", func(ctx context.Context) {
		controllerTokenSource, err := tool.makeControllerTokenSource()
		Expect(err).NotTo(HaveOccurred())
		controllerHTTP := tool.makeHttpClient(internalServiceAddr, controllerTokenSource)
		DeferCleanup(controllerHTTP.CloseIdleConnections)

		name := "protected-ssh-key-" + uuid.New()[24:32]
		ownerKey := protectedSSHKeyWithComment("users-owner")
		otherTenantKey := protectedSSHKeyWithComment("development-owner")
		updatedOwnerKey := protectedSSHKeyWithComment("users-owner-updated")
		deletedSecretIDs := make(map[string]bool)

		createSecret := func(tenant string, value string) *privatev1.Secret {
			GinkgoHelper()
			created := &privatev1.Secret{}
			requestProtectedSecretREST(ctx, controllerHTTP, http.MethodPost, "/api/private/v1/secrets",
				privatev1.Secret_builder{
					Metadata: privatev1.Metadata_builder{
						Name: name, Tenant: tenant, Project: auth.SystemProjectName,
					}.Build(),
					Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
					Data: map[string][]byte{"public_key": []byte(value)},
				}.Build(), created, http.StatusOK)
			Expect(created.GetId()).NotTo(BeEmpty())
			Expect(created.GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(created.GetMetadata().GetProject()).To(Equal(auth.SystemProjectName))
			DeferCleanup(func(cleanupCtx SpecContext) {
				if deletedSecretIDs[created.GetId()] {
					return
				}
				deleted := &privatev1.Secret{}
				requestProtectedSecretREST(cleanupCtx, controllerHTTP, http.MethodDelete,
					"/api/private/v1/secrets/"+created.GetId(), nil, deleted, http.StatusOK)
			})
			return created
		}

		ownerSecret := createSecret(usersGroup, ownerKey)
		otherSecret := createSecret("development", otherTenantKey)
		Expect(ownerSecret.GetId()).NotTo(Equal(otherSecret.GetId()))

		listByOwner := func(tenant string) *privatev1.SecretsListResponse {
			GinkgoHelper()
			filter := fmt.Sprintf("this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.name == %q",
				tenant, auth.SystemProjectName, name)
			query := url.Values{"filter": []string{filter}}
			listed := &privatev1.SecretsListResponse{}
			requestProtectedSecretREST(ctx, controllerHTTP, http.MethodGet,
				"/api/private/v1/secrets?"+query.Encode(), nil, listed, http.StatusOK)
			Expect(listed.GetSize()).To(Equal(int32(1)))
			Expect(listed.GetTotal()).To(Equal(int32(1)))
			Expect(listed.GetItems()).To(HaveLen(1))
			Expect(listed.GetItems()[0].GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(listed.GetItems()[0].GetMetadata().GetProject()).To(Equal(auth.SystemProjectName))
			Expect(listed.GetItems()[0].GetMetadata().GetName()).To(Equal(name))
			Expect(listed.GetItems()[0].GetData()).To(BeEmpty(), "List must not return Secret values")
			return listed
		}

		Expect(listByOwner(usersGroup).GetItems()[0].GetId()).To(Equal(ownerSecret.GetId()))
		Expect(listByOwner("development").GetItems()[0].GetId()).To(Equal(otherSecret.GetId()))

		getSecret := func(id string) *privatev1.Secret {
			GinkgoHelper()
			secret := &privatev1.Secret{}
			requestProtectedSecretREST(ctx, controllerHTTP, http.MethodGet,
				"/api/private/v1/secrets/"+id, nil, secret, http.StatusOK)
			return secret
		}
		Expect(getSecret(ownerSecret.GetId()).GetData()).To(HaveKeyWithValue("public_key", []byte(ownerKey)))
		Expect(getSecret(otherSecret.GetId()).GetData()).To(HaveKeyWithValue("public_key", []byte(otherTenantKey)))

		By("updating one tenant's key without changing the same-name key in the other tenant")
		updated := &privatev1.Secret{}
		updatePath := "/api/private/v1/secrets/" + ownerSecret.GetId() + "?updateMask=" +
			url.QueryEscape("data.public_key")
		requestProtectedSecretREST(ctx, controllerHTTP, http.MethodPatch, updatePath,
			privatev1.Secret_builder{
				Id: ownerSecret.GetId(), Data: map[string][]byte{"public_key": []byte(updatedOwnerKey)},
			}.Build(), updated, http.StatusOK)
		Expect(getSecret(ownerSecret.GetId()).GetData()).To(HaveKeyWithValue("public_key", []byte(updatedOwnerKey)))
		Expect(getSecret(otherSecret.GetId()).GetData()).To(HaveKeyWithValue("public_key", []byte(otherTenantKey)))

		By("hiding protected Secret metadata and values from the public tenant API")
		publicSecrets := publicv1.NewSecretsClient(tool.ExternalView().UserConn())
		publicFilter := fmt.Sprintf("this.metadata.name == %q", name)
		publicList, err := publicSecrets.List(ctx, publicv1.SecretsListRequest_builder{Filter: &publicFilter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(publicList.GetItems()).To(BeEmpty())
		for _, secret := range []*privatev1.Secret{ownerSecret, otherSecret} {
			_, err = publicSecrets.Get(ctx, publicv1.SecretsGetRequest_builder{Id: secret.GetId()}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		}

		By("materializing the protected key through the deployed ComputeInstance controller")
		network := createNetworkFixture(ctx, usersGroup, "")
		templateID := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		adminInstances := privatev1.NewComputeInstancesClient(tool.InternalView().AdminConn())
		privateAttachment := privatev1.ComputeNetworkAttachment_builder{
			Subnet: privatev1.SubnetLocalReference_builder{Id: network.subnetID}.Build(),
		}.Build()
		if network.securityGroupID != "" {
			privateAttachment.SetSecurityGroups([]*privatev1.SecurityGroupLocalReference{
				privatev1.SecurityGroupLocalReference_builder{Id: network.securityGroupID}.Build(),
			})
		}
		createdInstance, err := adminInstances.Create(ctx, privatev1.ComputeInstancesCreateRequest_builder{
			Object: privatev1.ComputeInstance_builder{
				Metadata: privatev1.Metadata_builder{Name: resourceFixtureName(), Tenant: usersGroup}.Build(),
				Spec: privatev1.ComputeInstanceSpec_builder{
					Template: privatev1.ComputeInstanceTemplateReference_builder{
						Id: templateID, Tenant: auth.SharedTenant,
					}.Build(),
					NetworkAttachments: []*privatev1.ComputeNetworkAttachment{privateAttachment},
					SshKey: privatev1.SecretReference_builder{
						Id: ownerSecret.GetId(), Name: name, Project: auth.SystemProjectName,
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		instanceID := createdInstance.GetObject().GetId()
		deferComputeInstanceDeletion(instanceID, tool.ExternalView().AdminConn())

		Eventually(func(g Gomega) {
			instances := &osacv1alpha1.ComputeInstanceList{}
			g.Expect(tool.KubeClient().List(ctx, instances, client.InNamespace(hubNamespace),
				client.MatchingLabels{kuberneteslabels.ComputeInstanceUuid: instanceID})).To(Succeed())
			if len(instances.Items) != 1 {
				g.Expect(instances.Items).To(HaveLen(1))
				return
			}
			g.Expect(instances.Items[0].Spec.SSHKey).To(Equal(updatedOwnerKey))
		}, 3*time.Minute, time.Second).Should(Succeed())

		publicInstance, err := publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn()).Get(ctx,
			publicv1.ComputeInstancesGetRequest_builder{Id: instanceID}.Build())
		Expect(err).NotTo(HaveOccurred())
		reference := publicInstance.GetObject().GetSpec().GetSshKey()
		Expect(reference).NotTo(BeNil(), "redaction should preserve the configured SSH-key reference")
		Expect(reference.GetId()).To(BeEmpty())
		Expect(reference.GetName()).To(BeEmpty())
		Expect(reference.GetProject()).To(BeEmpty())
		Expect(reference.GetTenant()).To(BeEmpty())
		_, err = publicv1.NewComputeInstancesClient(tool.ExternalView().UserConn()).Update(ctx,
			publicv1.ComputeInstancesUpdateRequest_builder{
				Object: publicv1.ComputeInstance_builder{
					Id: instanceID,
					Metadata: publicv1.Metadata_builder{
						Labels: map[string]string{"protected-secret-update": "preserve"},
					}.Build(),
					Spec: publicv1.ComputeInstanceSpec_builder{
						SshKey: publicv1.SecretReference_builder{}.Build(),
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels", "spec.ssh_key"}},
			}.Build())
		Expect(err).NotTo(HaveOccurred())
		storedInstance, err := privatev1.NewComputeInstancesClient(tool.InternalView().ControllerConn()).Get(ctx,
			privatev1.ComputeInstancesGetRequest_builder{Id: instanceID}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(storedInstance.GetObject().GetSpec().GetSshKey().GetId()).To(Equal(ownerSecret.GetId()))
		Expect(storedInstance.GetObject().GetSpec().GetSshKey().GetProject()).To(Equal(auth.SystemProjectName))

		By("deleting the owner Secret without affecting the same-name Secret in the other tenant")
		deleted := &privatev1.Secret{}
		requestProtectedSecretREST(ctx, controllerHTTP, http.MethodDelete,
			"/api/private/v1/secrets/"+ownerSecret.GetId(), nil, deleted, http.StatusOK)
		deletedSecretIDs[ownerSecret.GetId()] = true
		Expect(listByOwner("development").GetItems()[0].GetId()).To(Equal(otherSecret.GetId()))
		Expect(getSecret(otherSecret.GetId()).GetData()).To(HaveKeyWithValue("public_key", []byte(otherTenantKey)))
	})
})

func requestProtectedSecretREST(
	ctx context.Context,
	client *http.Client,
	method, path string,
	requestMessage proto.Message,
	responseMessage proto.Message,
	wantStatus int,
) {
	GinkgoHelper()
	var body io.Reader
	if requestMessage != nil {
		encoded, err := protojson.Marshal(requestMessage)
		Expect(err).NotTo(HaveOccurred())
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, path, body)
	Expect(err).NotTo(HaveOccurred())
	if requestMessage != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	Expect(err).NotTo(HaveOccurred())
	defer func() {
		Expect(response.Body.Close()).To(Succeed())
	}()
	responseBody, err := io.ReadAll(response.Body)
	Expect(err).NotTo(HaveOccurred())
	Expect(response.StatusCode).To(Equal(wantStatus),
		"private Secret REST %s %s returned HTTP %d with %d response bytes",
		method, strings.Split(path, "?")[0], response.StatusCode, len(responseBody))
	if responseMessage != nil {
		Expect(protojson.Unmarshal(responseBody, responseMessage)).To(Succeed())
	}
}

func protectedSSHKeyWithComment(comment string) string {
	key := strings.Fields(catalogItemFixtureSSHPublicKey)
	return fmt.Sprintf("%s %s %s", key[0], key[1], comment)
}

var _ = Describe("Protected Secret CLI management", Label("cli", "secrets", "area:core"), func() {
	It("creates, lists, describes, gets, edits, isolates, and deletes a protected Secret", func(ctx context.Context) {
		adminHome, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(os.RemoveAll(adminHome)).To(Succeed())
		})

		tenantHome, err := tool.NewCLIHomeDir()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(os.RemoveAll(tenantHome)).To(Succeed())
		})

		_, stderr, code := tool.RunCLI(ctx, adminHome,
			"login", "https://"+internalServiceAddr,
			"--private", "--insecure", "--flow=password",
			"--user="+adminUsername, "--password="+adminsPassword,
		)
		Expect(code).To(Equal(0), "private admin login failed: %s", stderr)

		_, stderr, code = tool.LoginCLI(ctx, tenantHome, userUsername, usersPassword)
		Expect(code).To(Equal(0), "tenant user login failed: %s", stderr)
		runAdminCLI := func(args ...string) (string, string, int) {
			return tool.RunCLI(ctx, adminHome,
				append([]string{"--tenant=" + usersGroup, "--project=" + auth.SystemProjectName}, args...)...,
			)
		}

		name := "protected-cli-" + uuid.New()[24:32]
		secretValue := "protected-secret-cli-value"
		updatedValue := "updated-protected-secret-cli-value"
		dataPath := filepath.Join(adminHome, "secret-data.txt")
		Expect(os.WriteFile(dataPath, []byte(secretValue), 0600)).To(Succeed())

		secretID := ""
		secretMayExist := true
		adminSecrets := privatev1.NewSecretsClient(tool.InternalView().AdminConn())
		DeferCleanup(func(cleanupCtx SpecContext) {
			if !secretMayExist {
				return
			}
			if secretID == "" {
				filter := fmt.Sprintf(
					"this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.name == %q",
					usersGroup, auth.SystemProjectName, name,
				)
				listed, listErr := adminSecrets.List(cleanupCtx, privatev1.SecretsListRequest_builder{
					Filter: &filter,
				}.Build())
				Expect(listErr).NotTo(HaveOccurred())
				if len(listed.GetItems()) == 0 {
					return
				}
				secretID = listed.GetItems()[0].GetId()
			}
			_, cleanupErr := adminSecrets.Delete(cleanupCtx, privatev1.SecretsDeleteRequest_builder{
				Id: secretID,
			}.Build())
			if status.Code(cleanupErr) != codes.NotFound {
				Expect(cleanupErr).NotTo(HaveOccurred())
			}
		})

		createOutput, createStderr, code := runAdminCLI(
			"create", "secret", "--name", name, "--from-file", "password="+dataPath,
		)
		Expect(code).To(Equal(0), "Secret create failed: %s%s", createOutput, createStderr)
		_, idOutput, found := strings.Cut(createOutput, "(ID: ")
		Expect(found).To(BeTrue(), "create output did not include the Secret ID: %s", createOutput)
		secretID = strings.TrimRight(strings.TrimSpace(idOutput), ").")
		Expect(secretID).NotTo(BeEmpty())

		filter := fmt.Sprintf(
			"this.metadata.tenant == %q && this.metadata.project == %q && this.metadata.name == %q",
			usersGroup, auth.SystemProjectName, name,
		)
		listOutput, listStderr, code := runAdminCLI(
			"get", "secrets", "--filter", filter,
		)
		Expect(code).To(Equal(0), "Secret List failed: %s%s", listOutput, listStderr)
		Expect(listOutput).To(ContainSubstring("TENANT"))
		Expect(listOutput).To(ContainSubstring(usersGroup))
		Expect(listOutput).To(ContainSubstring("PROJECT"))
		Expect(listOutput).To(ContainSubstring(auth.SystemProjectName))
		Expect(listOutput).To(ContainSubstring(name))
		Expect(listOutput).NotTo(ContainSubstring(secretValue))

		describeOutput, describeStderr, code := runAdminCLI(
			"describe", "secret", secretID,
		)
		Expect(code).To(Equal(0), "Secret Describe failed: %s%s", describeOutput, describeStderr)
		Expect(describeOutput).To(ContainSubstring(usersGroup))
		Expect(describeOutput).To(ContainSubstring(auth.SystemProjectName))
		Expect(describeOutput).To(ContainSubstring(fmt.Sprintf("password  (%d bytes)", len(secretValue))))
		Expect(describeOutput).NotTo(ContainSubstring(secretValue))

		decodeSecretValue := func(output string) string {
			GinkgoHelper()
			var object struct {
				Data map[string][]byte `json:"data"`
			}
			Expect(json.Unmarshal([]byte(output), &object)).To(Succeed())
			value, ok := object.Data["password"]
			Expect(ok).To(BeTrue(), "structured Secret output did not include the password key")
			return string(value)
		}

		getOutput, getStderr, code := runAdminCLI(
			"get", "secrets", secretID, "-o", "json",
		)
		Expect(code).To(Equal(0), "authorized Secret Get failed: %s", getStderr)
		Expect(decodeSecretValue(getOutput)).To(Equal(secretValue))

		editorPath := filepath.Join(adminHome, "secret-editor.sh")
		editorScript := "#!/bin/sh\n" +
			"python3 - \"$1\" <<'PY'\n" +
			"import base64, json, sys\n" +
			"path = sys.argv[1]\n" +
			"with open(path, encoding='utf-8') as file:\n" +
			"    secret = json.load(file)\n" +
			fmt.Sprintf("secret['data']['password'] = base64.b64encode(%q.encode()).decode('ascii')\n", updatedValue) +
			"with open(path, 'w', encoding='utf-8') as file:\n" +
			"    json.dump(secret, file)\n" +
			"PY\n"
		Expect(os.WriteFile(editorPath, []byte(editorScript), 0700)).To(Succeed())
		_, editStderr, code := tool.RunCLIWithEnv(ctx, adminHome, []string{"EDITOR=" + editorPath},
			"--tenant="+usersGroup, "--project="+auth.SystemProjectName,
			"edit", "secret", secretID, "-o", "json",
		)
		Expect(code).To(Equal(0), "Secret Edit failed: %s", editStderr)

		getOutput, getStderr, code = runAdminCLI(
			"get", "secrets", secretID, "-o", "json",
		)
		Expect(code).To(Equal(0), "updated Secret Get failed: %s", getStderr)
		Expect(decodeSecretValue(getOutput)).To(Equal(updatedValue))

		tenantOutput, tenantStderr, code := tool.RunCLI(ctx, tenantHome,
			"--tenant="+usersGroup,
			"get", "secrets", secretID, "-o", "json",
		)
		Expect(code).To(Equal(0), "tenant Get failed: %s", tenantStderr)
		Expect(tenantOutput).To(MatchJSON("[]"), "tenant Get should return an empty JSON list for the protected Secret")
		Expect(tenantOutput + tenantStderr).NotTo(ContainSubstring(name))
		Expect(tenantOutput + tenantStderr).NotTo(ContainSubstring(updatedValue))

		getOutput, getStderr, code = runAdminCLI(
			"get", "secrets", secretID, "-o", "json",
		)
		Expect(code).To(Equal(0), "admin could not Get the Secret after tenant isolation check: %s", getStderr)
		Expect(decodeSecretValue(getOutput)).To(Equal(updatedValue))

		_, deleteStderr, code := runAdminCLI(
			"delete", "secret", secretID,
		)
		Expect(code).To(Equal(0), "Secret Delete failed: %s", deleteStderr)

		postDeleteOutput, postDeleteStderr, code := runAdminCLI(
			"get", "secrets", secretID, "-o", "json",
		)
		Expect(code).To(Equal(0), "admin Get failed after Secret Delete: %s", postDeleteStderr)
		Expect(postDeleteOutput).To(MatchJSON("[]"), "admin Get should return an empty JSON list after Secret Delete")
		Expect(postDeleteOutput + postDeleteStderr).NotTo(ContainSubstring(name))
		Expect(postDeleteOutput + postDeleteStderr).NotTo(ContainSubstring(updatedValue))
		secretMayExist = false
	})
})
