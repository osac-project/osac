/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package create

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/metautil"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli/create/rolebinding"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	v1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func delegatedAccessCommand() *cobra.Command {
	var issuer, subject, role string
	var ids []string
	cmd := &cobra.Command{Use: "delegated-access", Short: "Grant a cloud provider admin delegated access to selected projects", Args: cobra.NoArgs}
	f := cmd.Flags()
	f.StringVar(&issuer, "issuer", "", "*URL* - Trusted provider issuer")
	f.StringVar(&subject, "subject", "", "*String* - Immutable provider subject")
	f.StringArrayVar(&ids, "project-id", nil, "*ID* - Live project ID (repeat for each project)")
	f.StringVar(&role, "role", "", "_NAME_ - Also grant this role to the support account if missing. This affects everyone using the account. Omit to leave its roles unchanged.")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		ctx := cmd.Context()
		cfg := config.SettingsFromContext(ctx)
		tenant := config.TenantFromContext(ctx)
		if !cfg.Armed() || cfg.Private() {
			return fmt.Errorf("delegated access setup requires a public API login")
		}
		if !cmd.Flags().Changed("tenant") || tenant == "" || tenant == "system" || tenant == "shared" {
			return fmt.Errorf("pass the target explicitly with --tenant")
		}
		if strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" || len(ids) == 0 {
			return fmt.Errorf("--issuer, --subject and at least one --project-id are required")
		}
		if f.Changed("role") && strings.TrimSpace(role) == "" {
			return fmt.Errorf("--role requires a role name")
		}
		for _, id := range ids {
			if strings.TrimSpace(id) == "" || id == "*" {
				return fmt.Errorf("each --project-id must name one project by ID")
			}
		}
		ids = slices.Clone(ids)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		conn, err := cfg.Connect(ctx, cmd.Flags())
		if err != nil {
			return err
		}
		defer func() {
			if err := conn.Close(); err != nil {
				cmd.PrintErrf("Warning: failed to close gRPC connection: %v\n", err)
			}
		}()
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		return setupDelegatedAccess(ctx, conn, cmd.OutOrStdout(), tenant, issuer, subject, ids, role)
	}
	return cmd
}

func setupDelegatedAccess(ctx context.Context, conn grpc.ClientConnInterface, out io.Writer, tenant, issuer, subject string, ids []string, role string) error {
	id, err := readySupportAccount(ctx, v1.NewServiceAccountsClient(conn), tenant)
	if err != nil {
		return err
	}
	use := v1.AccountUse_builder{Issuer: issuer, Subject: subject, ServiceAccount: v1.ServiceAccountReference_builder{Id: id}.Build()}.Build()
	for _, project := range ids {
		use.SetProjects(append(use.GetProjects(), v1.ProjectReference_builder{Id: project}.Build()))
	}
	return ensureSupportBindings(ctx, v1.NewRoleBindingsClient(conn), out, use, role)
}

func ensureSupportBindings(ctx context.Context, client v1.RoleBindingsClient, out io.Writer, use *v1.AccountUse, role string) error {
	roleBinding, useBinding, err := findSupportBindings(ctx, client, config.TenantFromContext(ctx), use, role)
	if err != nil {
		return err
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(use)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(data)
	grant := v1.RoleBinding_builder{
		Metadata: metautil.ForTenantCreate(ctx, fmt.Sprintf("support-use-%x", hash[:10])).Build(),
		Spec:     v1.RoleBindingSpec_builder{AccountUse: use}.Build(),
	}.Build()
	addRole := role != "" && roleBinding == ""
	if addRole {
		// Validate issuer and project scope before expanding a shared account's permissions.
		preview := metadata.AppendToOutgoingContext(ctx, "x-dry-run", "true")
		if _, err := rolebinding.Create(preview, client, grant); err != nil {
			return err
		}
		hash := sha256.Sum256([]byte(use.GetServiceAccount().GetId() + "\x00" + role))
		binding, err := rolebinding.Create(ctx, client, v1.RoleBinding_builder{
			Metadata: metautil.ForTenantCreate(ctx, fmt.Sprintf("support-role-%x", hash[:10])).Build(),
			Spec: v1.RoleBindingSpec_builder{
				Role:            v1.RoleReference_builder{Name: role}.Build(),
				ServiceAccounts: []*v1.ServiceAccountReference{use.GetServiceAccount()},
			}.Build(),
		}.Build())
		if err != nil {
			return err
		}
		roleBinding = binding.GetId()
	}
	if useBinding == "" {
		binding, err := rolebinding.Create(ctx, client, grant)
		if err != nil {
			if addRole {
				return fmt.Errorf("role binding %s was created and affects all account users; check account use before retrying: %w", roleBinding, err)
			}
			return err
		}
		useBinding = binding.GetId()
	}
	if role != "" {
		if _, err := fmt.Fprintf(out, "Role binding: %s\n", roleBinding); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "Account use binding: %s\n", useBinding)
	return err
}

func readySupportAccount(ctx context.Context, accounts v1.ServiceAccountsClient, tenant string) (string, error) {
	resp, err := accounts.Create(ctx, v1.ServiceAccountsCreateRequest_builder{EnsureTenantSupport: true, Object: v1.ServiceAccount_builder{
		Metadata: v1.Metadata_builder{Tenant: tenant, Name: "provider-support"}.Build(),
	}.Build()}.Build())
	if err != nil {
		return "", err
	}
	account := resp.GetObject()
	id := account.GetId()
	if id == "" || account.GetMetadata().GetTenant() != tenant {
		return "", fmt.Errorf("invalid support account response")
	}
	for {
		if account.GetStatus().GetState() == v1.ServiceAccountState_SERVICE_ACCOUNT_STATE_FAILED || account.GetMetadata().HasDeletionTimestamp() {
			return "", fmt.Errorf("support account provisioning failed")
		}
		if account.GetStatus().GetState() == v1.ServiceAccountState_SERVICE_ACCOUNT_STATE_READY {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
		got, err := accounts.Get(ctx, v1.ServiceAccountsGetRequest_builder{Id: id}.Build())
		if err != nil {
			return "", err
		}
		account = got.GetObject()
		if account.GetId() != id || account.GetMetadata().GetTenant() != tenant {
			return "", fmt.Errorf("support account identity changed")
		}
	}
	return id, nil
}

func findSupportBindings(ctx context.Context, client v1.RoleBindingsClient, tenant string, use *v1.AccountUse, role string) (string, string, error) {
	id := use.GetServiceAccount().GetId()
	match := fmt.Sprintf("this.spec.account_use.service_account.id == %q", id)
	if role != "" {
		match += fmt.Sprintf(" || this.spec.role.name == %q", role)
	}
	filter := fmt.Sprintf("this.metadata.tenant == %q && (%s)", tenant, match)
	var roleBinding, useBinding string
	for offset := int32(0); ; {
		page, err := client.List(ctx, v1.RoleBindingsListRequest_builder{Filter: &filter, Offset: &offset, Limit: new(int32(100))}.Build())
		if err != nil {
			return "", "", err
		}
		for _, rb := range page.GetItems() {
			if rb.GetMetadata().GetTenant() != tenant || rb.GetMetadata().HasDeletionTimestamp() {
				continue
			}
			s := rb.GetSpec()
			if role != "" && s.GetRole().GetName() == role && slices.ContainsFunc(s.GetServiceAccounts(), func(ref *v1.ServiceAccountReference) bool { return ref.GetId() == id }) {
				roleBinding = rb.GetId()
			}
			u := s.GetAccountUse()
			if u.GetIssuer() == use.GetIssuer() && u.GetSubject() == use.GetSubject() && u.GetServiceAccount().GetId() == id {
				existing := slices.Clone(u.GetProjects())
				slices.SortFunc(existing, func(a, b *v1.ProjectReference) int { return strings.Compare(a.GetId(), b.GetId()) })
				if slices.EqualFunc(existing, use.GetProjects(), func(a, b *v1.ProjectReference) bool { return a.GetId() == b.GetId() }) {
					useBinding = rb.GetId()
				}
			}
		}
		n := page.GetSize()
		if int(n) != len(page.GetItems()) {
			return "", "", fmt.Errorf("invalid binding page size")
		}
		if n == 0 || n >= page.GetTotal()-offset {
			break
		}
		offset += n
	}
	return roleBinding, useBinding, nil
}
