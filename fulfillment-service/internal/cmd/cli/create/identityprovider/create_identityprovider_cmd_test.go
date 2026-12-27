/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package identityprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type identityProvidersServer struct {
	publicv1.UnimplementedIdentityProvidersServer

	request   *publicv1.IdentityProvidersCreateRequest
	createErr error
}

func (s *identityProvidersServer) Create(_ context.Context, request *publicv1.IdentityProvidersCreateRequest) (*publicv1.IdentityProvidersCreateResponse, error) {
	if s.createErr != nil {
		return nil, s.createErr
	}
	s.request = request
	object := request.GetObject()
	return publicv1.IdentityProvidersCreateResponse_builder{
		Object: publicv1.IdentityProvider_builder{
			Id:       "idp-id",
			Metadata: object.GetMetadata(),
			Spec:     object.GetSpec(),
		}.Build(),
	}.Build(), nil
}

func newCommandContext(address string, stdout io.Writer) context.Context {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	settings, err := config.NewSettings().
		SetLogger(logger).
		SetDir(GinkgoT().TempDir()).
		Build()
	Expect(err).NotTo(HaveOccurred())
	settings.SetAddress(address)
	settings.SetPlaintext(true)

	console, err := terminal.NewConsole().
		SetLogger(logger).
		SetStdout(stdout).
		SetStderr(io.Discard).
		SetColorEnabled(false).
		Build()
	Expect(err).NotTo(HaveOccurred())

	ctx := logging.LoggerIntoContext(context.Background(), logger)
	ctx = config.SettingsIntoContext(ctx, settings)
	ctx = config.TenantIntoContext(ctx, "tenant-a")
	ctx = config.ProjectIntoContext(ctx, "project-a")
	return terminal.ConsoleIntoContext(ctx, console)
}

func fullArgs() identityProviderArgs {
	return identityProviderArgs{
		name:                  "corporate-idp",
		title:                 "Corporate OIDC",
		description:           "Corporate identity provider",
		enabled:               true,
		oidcIssuer:            "https://idp.example.com",
		oidcAuthorizationURL:  "https://idp.example.com/authorize",
		oidcTokenURL:          "https://idp.example.com/token",
		oidcClientID:          "client-id",
		oidcClientSecretName:  "oidc-client-secret",
		oidcDefaultScopes:     "openid profile email",
		oidcUserInfoURL:       "https://idp.example.com/userinfo",
		oidcJWKSURL:           "https://idp.example.com/jwks",
		oidcValidateSignature: true,
		oidcLogoutURL:         "https://idp.example.com/logout",
		output:                "text",
	}
}

var _ = Describe("Create identityprovider command", func() {
	Describe("command structure", func() {
		It("accepts no positional arguments", func() {
			cmd := Cmd()
			Expect(cmd.Use).To(Equal("identityprovider [FLAG...]"))
			Expect(cmd.Args).NotTo(BeNil())
			Expect(cmd.Args(cmd, []string{})).To(Succeed())
			Expect(cmd.Args(cmd, []string{"unexpected"})).NotTo(Succeed())
		})

		It("has the public protobuf alias", func() {
			cmd := Cmd()
			Expect(cmd.Aliases).To(ContainElement("osac.public.v1.IdentityProvider"))
		})

		It("registers all flags", func() {
			cmd := Cmd()
			for _, name := range []string{
				"name", "title", "description", "enabled",
				"oidc-issuer", "oidc-authorization-url", "oidc-token-url",
				"oidc-client-id", "oidc-client-secret-name", "oidc-default-scopes",
				"oidc-user-info-url", "oidc-jwks-url", "oidc-validate-signature",
				"oidc-logout-url", "output",
			} {
				Expect(cmd.Flags().Lookup(name)).NotTo(BeNil(), "flag %s should be registered", name)
			}
			Expect(cmd.Flags().Lookup("output").Shorthand).To(Equal("o"))
			Expect(cmd.Flags().Lookup("output").DefValue).To(Equal("text"))
			Expect(cmd.Flags().Lookup("enabled").DefValue).To(Equal("true"))
			Expect(cmd.Flags().Lookup("oidc-validate-signature").DefValue).To(Equal("true"))
		})

		It("documents the command and Secret prerequisite", func() {
			cmd := Cmd()
			Expect(cmd.Short).To(Equal("Create an identity provider"))
			Expect(cmd.Long).To(ContainSubstring("create identityprovider"))
			Expect(cmd.Long).To(ContainSubstring("--oidc-client-secret-name"))
			Expect(cmd.Long).To(ContainSubstring("value"))
			Expect(cmd.Long).To(ContainSubstring("--output json"))
		})
	})

	Describe("buildIdentityProvider", func() {
		It("maps all fields and the effective tenant without a project", func() {
			ctx := config.TenantIntoContext(context.Background(), "tenant-a")
			ctx = config.ProjectIntoContext(ctx, "project-a")
			idp := buildIdentityProvider(ctx, fullArgs())

			Expect(idp.GetMetadata().GetName()).To(Equal("corporate-idp"))
			Expect(idp.GetMetadata().GetTenant()).To(Equal("tenant-a"))
			Expect(idp.GetMetadata().GetProject()).To(BeEmpty())
			Expect(idp.GetSpec().GetTitle()).To(Equal("Corporate OIDC"))
			Expect(idp.GetSpec().GetDescription()).To(Equal("Corporate identity provider"))
			Expect(idp.GetSpec().GetEnabled()).To(BeTrue())

			oidc := idp.GetSpec().GetOidc()
			Expect(oidc.GetIssuer()).To(Equal("https://idp.example.com"))
			Expect(oidc.GetAuthorizationUrl()).To(Equal("https://idp.example.com/authorize"))
			Expect(oidc.GetTokenUrl()).To(Equal("https://idp.example.com/token"))
			Expect(oidc.GetClientId()).To(Equal("client-id"))
			Expect(oidc.GetClientSecretSecret().GetName()).To(Equal("oidc-client-secret"))
			Expect(oidc.GetDefaultScopes()).To(Equal("openid profile email"))
			Expect(oidc.GetUserInfoUrl()).To(Equal("https://idp.example.com/userinfo"))
			Expect(oidc.GetJwksUrl()).To(Equal("https://idp.example.com/jwks"))
			Expect(oidc.GetValidateSignature()).To(BeTrue())
			Expect(oidc.GetLogoutUrl()).To(Equal("https://idp.example.com/logout"))
		})

		It("uses required defaults and omits unset optional fields", func() {
			args := fullArgs()
			args.title = ""
			args.description = ""
			args.oidcDefaultScopes = ""
			args.oidcUserInfoURL = ""
			args.oidcJWKSURL = ""
			args.oidcLogoutURL = ""

			idp := buildIdentityProvider(context.Background(), args)
			Expect(idp.GetSpec().GetTitle()).To(BeEmpty())
			Expect(idp.GetSpec().HasDescription()).To(BeFalse())
			Expect(idp.GetSpec().GetEnabled()).To(BeTrue())
			Expect(idp.GetSpec().GetOidc().HasDefaultScopes()).To(BeFalse())
			Expect(idp.GetSpec().GetOidc().HasUserInfoUrl()).To(BeFalse())
			Expect(idp.GetSpec().GetOidc().HasJwksUrl()).To(BeFalse())
			Expect(idp.GetSpec().GetOidc().HasLogoutUrl()).To(BeFalse())
			Expect(idp.GetSpec().GetOidc().GetValidateSignature()).To(BeTrue())
		})
	})

	Describe("execution", func() {
		var (
			idps   *identityProvidersServer
			stdout *bytes.Buffer
		)

		BeforeEach(func() {
			idps = &identityProvidersServer{}
			stdout = &bytes.Buffer{}
		})

		runCommand := func(args ...string) error {
			server := testing.NewServer()
			DeferCleanup(server.Stop)
			publicv1.RegisterIdentityProvidersServer(server.Registrar(), idps)
			server.Start()
			cmd := Cmd()
			cmd.SetContext(newCommandContext(server.Address(), stdout))
			cmd.SetArgs(args)
			return cmd.Execute()
		}

		It("sends the requested IdP and renders human-readable output by default", func() {
			err := runCommand(
				"--name", "corporate-idp",
				"--title", "Corporate OIDC",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
			)
			Expect(err).NotTo(HaveOccurred())

			object := idps.request.GetObject()
			Expect(object.GetMetadata().GetName()).To(Equal("corporate-idp"))
			Expect(object.GetMetadata().GetTenant()).To(Equal("tenant-a"))
			Expect(object.GetMetadata().GetProject()).To(BeEmpty())
			Expect(object.GetSpec().GetTitle()).To(Equal("Corporate OIDC"))
			Expect(object.GetSpec().GetEnabled()).To(BeTrue())
			Expect(object.GetSpec().GetOidc().GetIssuer()).To(Equal("https://idp.example.com"))
			Expect(object.GetSpec().GetOidc().GetClientSecretSecret().GetName()).To(Equal("oidc-client-secret"))
			Expect(stdout.String()).To(Equal("Created identity provider 'corporate-idp' (ID: idp-id).\n"))
		})

		It("renders the created IdP as JSON", func() {
			err := runCommand(
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
				"--output", "json",
			)
			Expect(err).NotTo(HaveOccurred())

			var decoded struct {
				ID       string `json:"id"`
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					OIDC struct {
						ClientSecretSecret struct {
							Name string `json:"name"`
						} `json:"client_secret_secret"`
						ClientSecret any `json:"client_secret"`
						Value        any `json:"value"`
					} `json:"oidc"`
				} `json:"spec"`
			}
			Expect(json.Unmarshal(stdout.Bytes(), &decoded)).To(Succeed())
			Expect(decoded.ID).To(Equal("idp-id"))
			Expect(decoded.Metadata.Name).To(Equal("corporate-idp"))
			Expect(decoded.Spec.OIDC.ClientSecretSecret.Name).To(Equal("oidc-client-secret"))
			Expect(decoded.Spec.OIDC.ClientSecret).To(BeNil())
			Expect(decoded.Spec.OIDC.Value).To(BeNil())
		})

		DescribeTable("rejects missing required flags",
			func(args []string, expectedError string) {
				cmd := Cmd()
				cmd.SetContext(newCommandContext("unused", stdout))
				cmd.SetArgs(args)
				err := cmd.Execute()
				Expect(err).To(MatchError(ContainSubstring(expectedError)))
				Expect(stdout.String()).To(BeEmpty())
			},
			Entry("name", []string{
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
			}, "name is required"),
			Entry("issuer", []string{
				"--name", "corporate-idp",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
			}, "oidc-issuer is required"),
			Entry("authorization URL", []string{
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
			}, "oidc-authorization-url is required"),
			Entry("token URL", []string{
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
			}, "oidc-token-url is required"),
			Entry("client ID", []string{
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-secret-name", "oidc-client-secret",
			}, "oidc-client-id is required"),
			Entry("whitespace-only client ID", []string{
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "   ",
				"--oidc-client-secret-name", "oidc-client-secret",
			}, "oidc-client-id is required"),
			Entry("client-secret Secret", []string{
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
			}, "oidc-client-secret-name is required"),
		)

		It("rejects an unsupported output format", func() {
			err := runCommand(
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
				"--output", "yaml",
			)
			Expect(err).To(MatchError(ContainSubstring("unknown output format 'yaml'")))
			Expect(stdout.String()).To(BeEmpty())
		})
	})

	Describe("API errors", func() {
		It("surfaces create failures", func() {
			server := testing.NewServer()
			DeferCleanup(server.Stop)
			publicv1.RegisterIdentityProvidersServer(server.Registrar(), &identityProvidersServer{
				createErr: errors.New("secret not found"),
			})
			server.Start()
			stdout := &bytes.Buffer{}

			cmd := Cmd()
			cmd.SetContext(newCommandContext(server.Address(), stdout))
			cmd.SetArgs([]string{
				"--name", "corporate-idp",
				"--oidc-issuer", "https://idp.example.com",
				"--oidc-authorization-url", "https://idp.example.com/authorize",
				"--oidc-token-url", "https://idp.example.com/token",
				"--oidc-client-id", "client-id",
				"--oidc-client-secret-name", "oidc-client-secret",
			})
			err := cmd.Execute()
			Expect(err).To(MatchError(ContainSubstring("failed to create identity provider")))
			Expect(err).To(MatchError(ContainSubstring("secret not found")))
			Expect(stdout.String()).To(BeEmpty())
		})
	})
})
