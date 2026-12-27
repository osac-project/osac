/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package secret

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func formatSecret(s *publicv1.Secret) string {
	var buf bytes.Buffer
	RenderSecret(&buf, s)
	return buf.String()
}

var _ = Describe("Describe Secret", func() {
	Describe("Rendering tests", func() {
		It("should show '-' for optional fields when not set", func() {
			s := publicv1.Secret_builder{
				Id: "sec-001",
			}.Build()

			output := formatSecret(s)
			Expect(output).To(MatchRegexp(`Name:\s+-`))
			Expect(output).To(MatchRegexp(`Type:\s+Unspecified`))
			Expect(output).To(MatchRegexp(`Project:\s+-`))
			Expect(output).To(MatchRegexp(`Created:\s+-`))
			Expect(output).To(ContainSubstring("Labels:  (none)"))
			Expect(output).To(ContainSubstring("Data:  (none)"))
		})

		DescribeTable("should display the secret type",
			func(secretType publicv1.SecretType, expectedPattern string) {
				s := publicv1.Secret_builder{
					Id:   "sec-typed",
					Type: secretType,
				}.Build()

				Expect(formatSecret(s)).To(MatchRegexp(expectedPattern))
			},
			Entry("unspecified", publicv1.SecretType_SECRET_TYPE_UNSPECIFIED, `Type:\s+Unspecified`),
			Entry("pull secret", publicv1.SecretType_SECRET_TYPE_PULL_SECRET, `Type:\s+Pull Secret`),
			Entry("kubeconfig", publicv1.SecretType_SECRET_TYPE_KUBECONFIG, `Type:\s+Kubeconfig`),
			Entry("user data", publicv1.SecretType_SECRET_TYPE_USER_DATA, `Type:\s+User Data`),
			Entry("Windows user data", publicv1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA, `Type:\s+Windows User Data`),
			Entry("opaque", publicv1.SecretType_SECRET_TYPE_OPAQUE, `Type:\s+Opaque`),
			Entry("value", publicv1.SecretType_SECRET_TYPE_VALUE, `Type:\s+Value`),
			Entry("SSH public key", publicv1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY, `Type:\s+SSH Public Key`),
			Entry("service account credential", publicv1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL, `Type:\s+Service Account Credential`),
			Entry("breakglass credential", publicv1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL, `Type:\s+Breakglass Credential`),
		)

		It("should display all metadata fields when set", func() {
			s := publicv1.Secret_builder{
				Id: "sec-002",
				Metadata: publicv1.Metadata_builder{
					Name:              "my-tls-cert",
					Project:           "my-project",
					CreationTimestamp: timestamppb.Now(),
					Labels: map[string]string{
						"env":  "production",
						"team": "platform",
					},
				}.Build(),
			}.Build()

			output := formatSecret(s)
			Expect(output).To(ContainSubstring("sec-002"))
			Expect(output).To(ContainSubstring("my-tls-cert"))
			Expect(output).To(ContainSubstring("my-project"))
			Expect(output).To(ContainSubstring("Labels:"))
			Expect(output).To(ContainSubstring("env:"))
			Expect(output).To(ContainSubstring("production"))
			Expect(output).To(ContainSubstring("team:"))
			Expect(output).To(ContainSubstring("platform"))
		})

		It("should show data keys with byte sizes", func() {
			s := publicv1.Secret_builder{
				Id: "sec-003",
				Data: map[string][]byte{
					"tls.crt": []byte("cert-data-here"),
					"tls.key": []byte("key-data"),
				},
			}.Build()

			output := formatSecret(s)
			Expect(output).To(ContainSubstring("Data:"))
			Expect(output).To(ContainSubstring("tls.crt  (14 bytes)"))
			Expect(output).To(ContainSubstring("tls.key  (8 bytes)"))
		})

		It("should sort labels alphabetically", func() {
			s := publicv1.Secret_builder{
				Id: "sec-004",
				Metadata: publicv1.Metadata_builder{
					Labels: map[string]string{
						"z-label": "last",
						"a-label": "first",
					},
				}.Build(),
			}.Build()

			output := formatSecret(s)
			aIdx := bytes.Index([]byte(output), []byte("a-label"))
			zIdx := bytes.Index([]byte(output), []byte("z-label"))
			Expect(aIdx).To(BeNumerically("<", zIdx))
		})

		It("should sort data keys alphabetically", func() {
			s := publicv1.Secret_builder{
				Id: "sec-005",
				Data: map[string][]byte{
					"z-key": []byte("z"),
					"a-key": []byte("a"),
				},
			}.Build()

			output := formatSecret(s)
			aIdx := bytes.Index([]byte(output), []byte("a-key"))
			zIdx := bytes.Index([]byte(output), []byte("z-key"))
			Expect(aIdx).To(BeNumerically("<", zIdx))
		})

		It("should render a private Secret owner and project without exposing values", func() {
			s := privatev1.Secret_builder{
				Id: "sec-private",
				Metadata: privatev1.Metadata_builder{
					Name:    "protected",
					Tenant:  "acme",
					Project: "system",
				}.Build(),
				Data: map[string][]byte{"password": []byte("synthetic-secret-value")},
				Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
			}.Build()

			var output bytes.Buffer
			renderPrivateSecret(&output, s)
			Expect(output.String()).To(ContainSubstring("Tenant:"))
			Expect(output.String()).To(ContainSubstring("acme"))
			Expect(output.String()).To(ContainSubstring("Project:"))
			Expect(output.String()).To(ContainSubstring("system"))
			Expect(output.String()).To(ContainSubstring("password  (22 bytes)"))
			Expect(output.String()).NotTo(ContainSubstring("synthetic-secret-value"))
		})

		It("should have correct command alias", func() {
			cmd := Cmd()
			Expect(cmd.Aliases).To(ContainElement("secrets"))
		})
	})
})

type privateSecretDescribeServer struct {
	privatev1.UnimplementedSecretsServer
	listRequest *privatev1.SecretsListRequest
	getRequest  *privatev1.SecretsGetRequest
}

func (s *privateSecretDescribeServer) List(_ context.Context, request *privatev1.SecretsListRequest) (*privatev1.SecretsListResponse, error) {
	s.listRequest = request
	item := privatev1.Secret_builder{
		Id: "private-secret-id",
		Metadata: privatev1.Metadata_builder{
			Name: "protected",
		}.Build(),
	}.Build()
	return privatev1.SecretsListResponse_builder{
		Items: []*privatev1.Secret{item},
		Size:  1,
		Total: 1,
	}.Build(), nil
}

func (s *privateSecretDescribeServer) Get(_ context.Context, request *privatev1.SecretsGetRequest) (*privatev1.SecretsGetResponse, error) {
	s.getRequest = request
	item := privatev1.Secret_builder{
		Id: "private-secret-id",
		Metadata: privatev1.Metadata_builder{
			Name:    "protected",
			Tenant:  "acme",
			Project: "system",
		}.Build(),
		Data: map[string][]byte{"password": []byte("synthetic-secret-value")},
		Type: privatev1.SecretType_SECRET_TYPE_OPAQUE,
	}.Build()
	return privatev1.SecretsGetResponse_builder{Object: item}.Build(), nil
}

type publicSecretDescribeServer struct {
	publicv1.UnimplementedSecretsServer
	listRequest *publicv1.SecretsListRequest
	getRequest  *publicv1.SecretsGetRequest
	listErr     error
	getErr      error
}

func (s *publicSecretDescribeServer) List(_ context.Context, request *publicv1.SecretsListRequest) (*publicv1.SecretsListResponse, error) {
	s.listRequest = request
	if s.listErr != nil {
		return nil, s.listErr
	}
	item := publicv1.Secret_builder{
		Id: "public-secret-id",
		Metadata: publicv1.Metadata_builder{
			Name: "public",
		}.Build(),
	}.Build()
	return publicv1.SecretsListResponse_builder{
		Items: []*publicv1.Secret{item},
		Size:  1,
		Total: 1,
	}.Build(), nil
}

func (s *publicSecretDescribeServer) Get(_ context.Context, request *publicv1.SecretsGetRequest) (*publicv1.SecretsGetResponse, error) {
	s.getRequest = request
	if s.getErr != nil {
		return nil, s.getErr
	}
	item := publicv1.Secret_builder{
		Id: "public-secret-id",
		Metadata: publicv1.Metadata_builder{
			Name:    "public",
			Tenant:  "acme",
			Project: "system",
		}.Build(),
		Data: map[string][]byte{"password": []byte("public-synthetic-value")},
		Type: publicv1.SecretType_SECRET_TYPE_OPAQUE,
	}.Build()
	return publicv1.SecretsGetResponse_builder{Object: item}.Build(), nil
}

func describeSecretTestContext(server *testing.Server, stdout io.Writer, private bool) context.Context {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	settings, err := config.NewSettings().
		SetLogger(logger).
		SetDir(GinkgoT().TempDir()).
		Build()
	Expect(err).NotTo(HaveOccurred())
	settings.SetAddress(server.Address())
	settings.SetPlaintext(true)
	settings.SetPrivate(private)

	console, err := terminal.NewConsole().
		SetLogger(logger).
		SetStdout(stdout).
		SetStderr(io.Discard).
		Build()
	Expect(err).NotTo(HaveOccurred())

	ctx := logging.LoggerIntoContext(context.Background(), logger)
	ctx = config.SettingsIntoContext(ctx, settings)
	ctx = config.TenantIntoContext(ctx, "acme")
	ctx = config.ProjectIntoContext(ctx, "system")
	return terminal.ConsoleIntoContext(ctx, console)
}

var _ = Describe("Describe secret command execution", func() {
	It("uses the private API and applies tenant and project scope", func() {
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		secrets := &privateSecretDescribeServer{}
		privatev1.RegisterSecretsServer(server.Registrar(), secrets)
		server.Start()

		var stdout bytes.Buffer
		cmd := Cmd()
		cmd.SetContext(describeSecretTestContext(server, &stdout, true))
		cmd.SetArgs([]string{"protected"})
		Expect(cmd.Execute()).To(Succeed())

		Expect(secrets.listRequest.GetFilter()).To(ContainSubstring("this.metadata.tenant == \"acme\""))
		Expect(secrets.listRequest.GetFilter()).To(ContainSubstring("this.metadata.project == \"system\""))
		Expect(secrets.getRequest.GetId()).To(Equal("private-secret-id"))
		Expect(stdout.String()).To(ContainSubstring("Tenant:"))
		Expect(stdout.String()).To(ContainSubstring("acme"))
		Expect(stdout.String()).To(ContainSubstring("Project:"))
		Expect(stdout.String()).To(ContainSubstring("system"))
		Expect(stdout.String()).To(ContainSubstring("password  (22 bytes)"))
		Expect(stdout.String()).NotTo(ContainSubstring("synthetic-secret-value"))
	})

	It("keeps public Describe on the public API", func() {
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		secrets := &publicSecretDescribeServer{}
		publicv1.RegisterSecretsServer(server.Registrar(), secrets)
		server.Start()

		var stdout bytes.Buffer
		cmd := Cmd()
		cmd.SetContext(describeSecretTestContext(server, &stdout, false))
		cmd.SetArgs([]string{"public"})
		Expect(cmd.Execute()).To(Succeed())

		Expect(secrets.listRequest.GetFilter()).To(ContainSubstring("this.metadata.tenant == \"acme\""))
		Expect(secrets.listRequest.GetFilter()).To(ContainSubstring("this.metadata.project == \"system\""))
		Expect(secrets.getRequest.GetId()).To(Equal("public-secret-id"))
		Expect(stdout.String()).NotTo(ContainSubstring("public-synthetic-value"))
	})

	It("returns public List failures to the caller", func() {
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		secrets := &publicSecretDescribeServer{listErr: errors.New("list unavailable")}
		publicv1.RegisterSecretsServer(server.Registrar(), secrets)
		server.Start()

		var stdout bytes.Buffer
		cmd := Cmd()
		cmd.SetContext(describeSecretTestContext(server, &stdout, false))
		cmd.SetArgs([]string{"public"})
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to describe secret"))
		Expect(err.Error()).To(ContainSubstring("list unavailable"))
		Expect(secrets.getRequest).To(BeNil())
	})

	It("returns public Get failures to the caller", func() {
		server := testing.NewServer()
		DeferCleanup(server.Stop)
		secrets := &publicSecretDescribeServer{getErr: errors.New("Get unavailable")}
		publicv1.RegisterSecretsServer(server.Registrar(), secrets)
		server.Start()

		var stdout bytes.Buffer
		cmd := Cmd()
		cmd.SetContext(describeSecretTestContext(server, &stdout, false))
		cmd.SetArgs([]string{"public"})
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to get secret details"))
		Expect(err.Error()).To(ContainSubstring("Get unavailable"))
		Expect(stdout.String()).To(BeEmpty())
	})
})
