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
	"fmt"
	"io"
	"sort"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/lookup"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func Cmd() *cobra.Command {
	runner := &runnerContext{}
	result := &cobra.Command{
		Use:                   "secret [FLAG...] ID|NAME",
		Aliases:               []string{"secrets"},
		Short:                 shortHelp,
		Long:                  longHelp,
		DisableFlagsInUseLine: true,
		Args:                  cobra.ExactArgs(1),
		RunE:                  runner.run,
	}
	return result
}

type runnerContext struct {
	console *terminal.Console
}

func (c *runnerContext) run(cmd *cobra.Command, args []string) error {
	ref := args[0]

	ctx := cmd.Context()

	c.console = terminal.ConsoleFromContext(ctx)

	cfg := config.SettingsFromContext(ctx)
	if !cfg.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}

	conn, err := cfg.Connect(ctx, cmd.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	helper, err := reflection.NewHelper().
		SetLogger(logging.LoggerFromContext(ctx)).
		SetConnection(conn).
		AddPackages(cfg.Packages()).
		SetTenantFunc(config.TenantFromContext).
		SetProjectFunc(config.ProjectFromContext).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create reflection helper: %w", err)
	}
	objectHelper := helper.Lookup("secret")
	if objectHelper == nil {
		return fmt.Errorf("secret type is not available in the selected API package")
	}

	matched, err := lookup.Find(ref, "secret", func(filter string, limit int32) ([]proto.Message, error) {
		result, err := objectHelper.List(ctx, reflection.ListOptions{Filter: filter, Limit: limit})
		if err != nil {
			return nil, fmt.Errorf("failed to describe secret: %w", err)
		}
		return result.Items, nil
	})
	if err != nil {
		return err
	}

	// Fetch the full Secret via Get to include data keys.
	secret, err := objectHelper.Get(ctx, objectHelper.GetId(matched))
	if err != nil {
		return fmt.Errorf("failed to get secret details: %w", err)
	}

	switch value := secret.(type) {
	case *publicv1.Secret:
		RenderSecret(c.console, value)
	case *privatev1.Secret:
		renderPrivateSecret(c.console, value)
	default:
		return fmt.Errorf("unexpected secret message type %T", secret)
	}

	return nil
}

// RenderSecret writes a formatted description of a secret to w.
func RenderSecret(w io.Writer, secret *publicv1.Secret) {
	renderSecretDetails(w, secretDetailsFromPublic(secret))
}

func renderPrivateSecret(w io.Writer, secret *privatev1.Secret) {
	renderSecretDetails(w, secretDetailsFromPrivate(secret))
}

type secretDetails struct {
	id         string
	name       string
	tenant     string
	project    string
	secretType string
	created    string
	labels     map[string]string
	data       map[string][]byte
}

func secretDetailsFromPublic(secret *publicv1.Secret) secretDetails {
	metadata := secret.GetMetadata()
	return secretDetails{
		id:         secret.GetId(),
		name:       metadata.GetName(),
		tenant:     metadata.GetTenant(),
		project:    metadata.GetProject(),
		secretType: formatSecretType(int32(secret.GetType())),
		created:    formatSecretCreated(metadata.GetCreationTimestamp()),
		labels:     metadata.GetLabels(),
		data:       secret.GetData(),
	}
}

func secretDetailsFromPrivate(secret *privatev1.Secret) secretDetails {
	metadata := secret.GetMetadata()
	return secretDetails{
		id:         secret.GetId(),
		name:       metadata.GetName(),
		tenant:     metadata.GetTenant(),
		project:    metadata.GetProject(),
		secretType: formatSecretType(int32(secret.GetType())),
		created:    formatSecretCreated(metadata.GetCreationTimestamp()),
		labels:     metadata.GetLabels(),
		data:       secret.GetData(),
	}
}

func formatSecretCreated(timestamp *timestamppb.Timestamp) string {
	if timestamp == nil {
		return "-"
	}
	return timestamp.AsTime().Format("2006-01-02T15:04:05Z")
}

func renderSecretDetails(w io.Writer, secret secretDetails) {
	writer := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	fmt.Fprintf(writer, "ID:\t%s\n", secret.id)
	fmt.Fprintf(writer, "Name:\t%s\n", valueOrDash(secret.name))
	fmt.Fprintf(writer, "Tenant:\t%s\n", valueOrDash(secret.tenant))
	fmt.Fprintf(writer, "Project:\t%s\n", valueOrDash(secret.project))
	fmt.Fprintf(writer, "Type:\t%s\n", secret.secretType)
	fmt.Fprintf(writer, "Created:\t%s\n", secret.created)
	writer.Flush()

	if len(secret.labels) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Labels:")
		lw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		keys := make([]string, 0, len(secret.labels))
		for k := range secret.labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(lw, "  %s:\t%s\n", k, secret.labels[k])
		}
		lw.Flush()
	} else {
		fmt.Fprintln(w, "Labels:  (none)")
	}

	if len(secret.data) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Data:")
		keys := make([]string, 0, len(secret.data))
		for k := range secret.data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "  %s  (%d bytes)\n", k, len(secret.data[k]))
		}
	} else {
		fmt.Fprintln(w, "Data:  (none)")
	}
}

func valueOrDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func formatSecretType(value int32) string {
	switch publicv1.SecretType(value) {
	case publicv1.SecretType_SECRET_TYPE_PULL_SECRET:
		return "Pull Secret"
	case publicv1.SecretType_SECRET_TYPE_KUBECONFIG:
		return "Kubeconfig"
	case publicv1.SecretType_SECRET_TYPE_USER_DATA:
		return "User Data"
	case publicv1.SecretType_SECRET_TYPE_WINDOWS_USER_DATA:
		return "Windows User Data"
	case publicv1.SecretType_SECRET_TYPE_OPAQUE:
		return "Opaque"
	case publicv1.SecretType_SECRET_TYPE_VALUE:
		return "Value"
	case publicv1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY:
		return "SSH Public Key"
	case publicv1.SecretType_SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL:
		return "Service Account Credential"
	case publicv1.SecretType_SECRET_TYPE_BREAKGLASS_CREDENTIAL:
		return "Breakglass Credential"
	default:
		return "Unspecified"
	}
}

const shortHelp = `Describe a secret`

const longHelp = `
Display detailed information about a secret, referenced by identifier or name.

The output shows metadata and data key names with their sizes. Secret values are not displayed;
use {{ bt }}get secret <name> -o yaml{{ bt }} to retrieve actual values.

Examples:

{{ bt 3 }}shell
# Describe a secret by name:
{{ binary }} describe secret my-tls-cert
{{ bt 3 }}

{{ bt 3 }}shell
# Describe a secret by identifier:
{{ binary }} describe secret 019e5fee-0742-78b7-8c4a-e2501f44783a
{{ bt 3 }}
`
