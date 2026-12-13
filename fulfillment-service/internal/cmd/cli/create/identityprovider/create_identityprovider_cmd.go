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
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const (
	outputText = "text"
	outputJSON = "json"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "identityprovider [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.IdentityProvider)(nil)))},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVarP(&runner.args.name, "name", "n", "", nameFlagHelp)
	flags.StringVar(&runner.args.title, "title", "", titleFlagHelp)
	flags.StringVar(&runner.args.description, "description", "", descriptionFlagHelp)
	flags.BoolVar(&runner.args.enabled, "enabled", true, enabledFlagHelp)
	flags.StringVar(&runner.args.oidcIssuer, "oidc-issuer", "", oidcIssuerFlagHelp)
	flags.StringVar(&runner.args.oidcAuthorizationURL, "oidc-authorization-url", "", oidcAuthorizationURLFlagHelp)
	flags.StringVar(&runner.args.oidcTokenURL, "oidc-token-url", "", oidcTokenURLFlagHelp)
	flags.StringVar(&runner.args.oidcClientID, "oidc-client-id", "", oidcClientIDFlagHelp)
	flags.StringVar(&runner.args.oidcClientSecretName, "oidc-client-secret-name", "", oidcClientSecretNameFlagHelp)
	flags.StringVar(&runner.args.oidcDefaultScopes, "oidc-default-scopes", "", oidcDefaultScopesFlagHelp)
	flags.StringVar(&runner.args.oidcUserInfoURL, "oidc-user-info-url", "", oidcUserInfoURLFlagHelp)
	flags.StringVar(&runner.args.oidcJWKSURL, "oidc-jwks-url", "", oidcJWKSURLFlagHelp)
	flags.BoolVar(&runner.args.oidcValidateSignature, "oidc-validate-signature", true, oidcValidateSignatureFlagHelp)
	flags.StringVar(&runner.args.oidcLogoutURL, "oidc-logout-url", "", oidcLogoutURLFlagHelp)
	flags.StringVarP(&runner.args.output, "output", "o", outputText, outputFlagHelp)
	return result
}

type identityProviderArgs struct {
	name                  string
	title                 string
	description           string
	enabled               bool
	oidcIssuer            string
	oidcAuthorizationURL  string
	oidcTokenURL          string
	oidcClientID          string
	oidcClientSecretName  string
	oidcDefaultScopes     string
	oidcUserInfoURL       string
	oidcJWKSURL           string
	oidcValidateSignature bool
	oidcLogoutURL         string
	output                string
}

type runnerContext struct {
	args     identityProviderArgs
	logger   *slog.Logger
	console  *terminal.Console
	settings *config.Settings
}

func (args identityProviderArgs) validate() error {
	switch {
	case args.name == "":
		return fmt.Errorf("name is required")
	case args.oidcIssuer == "":
		return fmt.Errorf("oidc-issuer is required")
	case args.oidcAuthorizationURL == "":
		return fmt.Errorf("oidc-authorization-url is required")
	case args.oidcTokenURL == "":
		return fmt.Errorf("oidc-token-url is required")
	case strings.TrimSpace(args.oidcClientID) == "":
		return fmt.Errorf("oidc-client-id is required")
	case args.oidcClientSecretName == "":
		return fmt.Errorf("oidc-client-secret-name is required")
	default:
		return nil
	}
}

func (c *runnerContext) run(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()

	c.logger = logging.LoggerFromContext(ctx)
	c.console = terminal.ConsoleFromContext(ctx)
	c.settings = config.SettingsFromContext(ctx)
	if !c.settings.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	if c.args.output != outputText && c.args.output != outputJSON {
		return fmt.Errorf("unknown output format '%s', should be '%s' or '%s'",
			c.args.output, outputText, outputJSON)
	}
	if err := c.args.validate(); err != nil {
		return err
	}

	conn, err := c.settings.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	client := publicv1.NewIdentityProvidersClient(conn)
	response, err := client.Create(ctx, publicv1.IdentityProvidersCreateRequest_builder{
		Object: buildIdentityProvider(ctx, c.args),
	}.Build())
	if err != nil {
		return fmt.Errorf("failed to create identity provider: %w", err)
	}

	idp := response.GetObject()
	if c.args.output == outputJSON {
		return renderJSON(c.console, idp)
	}

	c.console.Infof(ctx, "Created identity provider '%s' (ID: %s).\n",
		idp.GetMetadata().GetName(), idp.GetId())
	return nil
}

func buildIdentityProvider(ctx context.Context, args identityProviderArgs) *publicv1.IdentityProvider {
	oidc := publicv1.OidcConfig_builder{
		AuthorizationUrl:  args.oidcAuthorizationURL,
		TokenUrl:          args.oidcTokenURL,
		ClientId:          args.oidcClientID,
		Issuer:            args.oidcIssuer,
		ValidateSignature: proto.Bool(args.oidcValidateSignature),
		ClientSecretSecret: &publicv1.SecretLocalReference{
			Name: args.oidcClientSecretName,
		},
	}
	if args.oidcDefaultScopes != "" {
		oidc.DefaultScopes = proto.String(args.oidcDefaultScopes)
	}
	if args.oidcUserInfoURL != "" {
		oidc.UserInfoUrl = proto.String(args.oidcUserInfoURL)
	}
	if args.oidcJWKSURL != "" {
		oidc.JwksUrl = proto.String(args.oidcJWKSURL)
	}
	if args.oidcLogoutURL != "" {
		oidc.LogoutUrl = proto.String(args.oidcLogoutURL)
	}

	spec := publicv1.IdentityProviderSpec_builder{
		Title:   args.title,
		Enabled: args.enabled,
		Oidc:    oidc.Build(),
	}
	if args.description != "" {
		spec.Description = proto.String(args.description)
	}

	return publicv1.IdentityProvider_builder{
		Metadata: metautil.ForTenantCreate(ctx, args.name).Build(),
		Spec:     spec.Build(),
	}.Build()
}

const shortHelp = `Create an identity provider`

const longHelp = `
Create an OIDC identity provider without preparing a manifest.

The referenced client-secret Secret must already exist in the selected tenant, have type {{ bt }}value{{ bt }}, and
contain a {{ bt }}value{{ bt }} entry. All OIDC URLs must use HTTPS.

To create an identity provider:

{{ bt 3 }}shell
{{ binary }} create identityprovider \
  --name corporate-idp \
  --title "Corporate OIDC" \
  --oidc-issuer https://idp.example.com \
  --oidc-authorization-url https://idp.example.com/authorize \
  --oidc-token-url https://idp.example.com/token \
  --oidc-client-id client-id \
  --oidc-client-secret-name oidc-client-secret
{{ bt 3 }}

To emit JSON for scripting:

{{ bt 3 }}shell
{{ binary }} create identityprovider ... --output json
{{ bt 3 }}
`

const nameFlagHelp = `
_NAME_ - Name of the identity provider.
`

const titleFlagHelp = `
_TITLE_ - Human-readable title shown to users.
`

const descriptionFlagHelp = `
_DESCRIPTION_ - Human-readable description of the identity provider.
`

const enabledFlagHelp = `
_[BOOLEAN]_ - Whether the identity provider is enabled. Defaults to true.
`

const oidcIssuerFlagHelp = `
_URL_ - OIDC issuer URL.
`

const oidcAuthorizationURLFlagHelp = `
_URL_ - OIDC authorization endpoint URL.
`

const oidcTokenURLFlagHelp = `
_URL_ - OIDC token endpoint URL.
`

const oidcClientIDFlagHelp = `
_ID_ - OIDC client identifier.
`

const oidcClientSecretNameFlagHelp = `
_NAME_ - Name of an existing same-tenant value Secret containing the OIDC client secret.
`

const oidcDefaultScopesFlagHelp = `
_SCOPES_ - Space-separated OIDC scopes.
`

const oidcUserInfoURLFlagHelp = `
_URL_ - Optional OIDC UserInfo endpoint URL.
`

const oidcJWKSURLFlagHelp = `
_URL_ - Optional OIDC JSON Web Key Set URL.
`

const oidcValidateSignatureFlagHelp = `
_[BOOLEAN]_ - Whether to validate ID token signatures. Defaults to true.
`

const oidcLogoutURLFlagHelp = `
_URL_ - Optional OIDC logout URL.
`

const outputFlagHelp = `
_FORMAT_ - Output format: {{ bt }}text{{ bt }} or {{ bt }}json{{ bt }}.
`

func renderJSON(console *terminal.Console, message proto.Message) error {
	data, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(message)
	if err != nil {
		return fmt.Errorf("failed to serialize identity provider: %w", err)
	}
	if _, err := console.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("failed to write JSON output: %w", err)
	}
	return nil
}
