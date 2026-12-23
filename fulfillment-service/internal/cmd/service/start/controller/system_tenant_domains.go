/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func initializeSystemTenantDomains(
	ctx context.Context,
	logger *slog.Logger,
	client privatev1.TenantsClient,
	domains []string,
) error {
	if len(domains) == 0 {
		return nil
	}

	response, err := client.Get(ctx, privatev1.TenantsGetRequest_builder{Id: auth.SystemTenant}.Build())
	if err != nil {
		return fmt.Errorf("failed to read system tenant while initializing domains: %w", err)
	}
	tenant := response.GetObject()
	if tenant == nil {
		return fmt.Errorf("system tenant was not returned while initializing domains")
	}

	existingDomains := tenant.GetSpec().GetDomains()
	mergedDomains := slices.Clone(existingDomains)
	for _, domain := range domains {
		if !slices.Contains(mergedDomains, domain) {
			mergedDomains = append(mergedDomains, domain)
		}
	}
	if slices.Equal(existingDomains, mergedDomains) {
		return nil
	}

	tenant.SetSpec(privatev1.TenantSpec_builder{Domains: mergedDomains}.Build())
	if _, err := client.Update(ctx, privatev1.TenantsUpdateRequest_builder{
		Object: tenant,
		UpdateMask: &fieldmaskpb.FieldMask{
			Paths: []string{"spec.domains"},
		},
		Lock: true,
	}.Build()); err != nil {
		return fmt.Errorf("failed to initialize system tenant domains: %w", err)
	}

	logger.InfoContext(ctx, "Initialized system tenant domains",
		slog.Any("domains", mergedDomains),
	)
	return nil
}
