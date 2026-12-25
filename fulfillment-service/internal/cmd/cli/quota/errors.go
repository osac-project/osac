/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package quota

import (
	"fmt"

	grpcstatus "google.golang.org/grpc/status"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// formatRPCError includes quota failure details when the server attaches them.
func formatRPCError(err error) error {
	if err == nil {
		return nil
	}
	status, ok := grpcstatus.FromError(err)
	if !ok {
		return err
	}
	for _, detail := range status.Details() {
		failure, ok := detail.(*publicv1.QuotaFailure)
		if !ok || failure == nil {
			continue
		}
		return fmt.Errorf(
			"%s: dimension %q, limit %d, usage %d",
			status.Message(),
			failure.GetDimension(),
			failure.GetLimit(),
			failure.GetUsage(),
		)
	}
	return err
}
