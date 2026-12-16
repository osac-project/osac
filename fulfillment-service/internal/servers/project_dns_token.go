/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"crypto/rand"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5/pgconn"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// projectDNSTokenAlphabet is the lowercase base32 alphabet that project DNS
// tokens are drawn from. Each byte of randomness selects one character by
// masking its five low bits, so every character is equally likely.
const projectDNSTokenAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// projectDNSTokenPattern is the exact shape of a project DNS token, shared by
// the assignment helper and the issued token registry.
var projectDNSTokenPattern = regexp.MustCompile(`^[a-z2-7]{5}$`)

// maxProjectDNSTokenDraws bounds how many candidates one assignment may draw
// when every candidate collides with an issued token.
const maxProjectDNSTokenDraws = 32

// projectDNSTokenLength is the number of characters in a project DNS token.
const projectDNSTokenLength = 5

// newProjectDNSToken draws a random project DNS token: five independent
// characters from a-z and 2-7. It never derives the value from any project,
// tenant or user identity.
func newProjectDNSToken() (string, error) {
	raw := make([]byte, projectDNSTokenLength)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("failed to draw a project DNS token: %w", err)
	}
	token := make([]byte, len(raw))
	for i, b := range raw {
		token[i] = projectDNSTokenAlphabet[b&31]
	}
	return string(token), nil
}

// ensureProjectDNSToken returns the locked project's existing DNS token, or
// reserves a fresh one and stores it on the project. It runs entirely inside
// the caller's transaction: the project row is locked with SELECT FOR UPDATE,
// the reservation is a deployment-wide unique insert, and the project write
// uses the same transaction, so a caller rollback releases the reservation.
// The caller supplies the project's immutable identifier, expected tenant and
// full name — the tenant's default project has an empty full name. A project
// that is missing, invisible, being deleted or different from that identity
// is refused before any draw. The returned token is provisional until the
// caller's transaction commits.
func ensureProjectDNSToken(
	ctx context.Context,
	projects *dao.GenericDAO[*privatev1.Project],
	projectID, tenant, fullName string,
	draw func() (string, error),
) (token string, err error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return "", err
	}
	defer tx.ReportError(&err)

	if projectID == "" || tenant == "" {
		return "", grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"project identifier and tenant are mandatory",
		)
	}

	// The lock request applies the caller's visibility first, so a project
	// outside it is not found rather than locked:
	getResponse, err := projects.Get().SetId(projectID).SetLock(true).Do(ctx)
	if err != nil {
		return "", ConvertDAOErrorToGRPC(err, "get", projectID)
	}
	project := getResponse.GetObject()

	// A project that does not match the expected identity is refused the
	// same way as a missing one, without revealing whether it exists:
	metadata := project.GetMetadata()
	if metadata.GetTenant() != tenant || metadata.GetName() != fullName {
		return "", grpcstatus.Errorf(
			grpccodes.NotFound,
			"object with identifier '%s' not found",
			projectID,
		)
	}
	if metadata.GetDeletionTimestamp() != nil {
		return "", grpcstatus.Errorf(
			grpccodes.FailedPrecondition,
			"project with identifier '%s' is being deleted",
			projectID,
		)
	}

	// A project that already has a token never draws again:
	status := project.GetStatus()
	if status.HasDnsToken() {
		stored := status.GetDnsToken()
		if !projectDNSTokenPattern.MatchString(stored) {
			return "", grpcstatus.Errorf(
				grpccodes.DataLoss,
				"project with identifier '%s' has an invalid stored DNS token",
				projectID,
			)
		}
		return stored, nil
	}

	// Draw candidates until one is reserved in the deployment-wide registry.
	// Only a genuine collision redraws: a failed statement ends the call.
	reserved := ""
	for range maxProjectDNSTokenDraws {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		var candidate string
		candidate, err = draw()
		if err != nil {
			return "", err
		}
		var tag pgconn.CommandTag
		tag, err = tx.Exec(
			ctx,
			`insert into issued_project_dns_tokens (token)
			 values ($1)
			 on conflict (token) do nothing`,
			candidate,
		)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		reserved = candidate
		break
	}
	if reserved == "" {
		return "", grpcstatus.Errorf(
			grpccodes.ResourceExhausted,
			"failed to reserve a DNS token for project with identifier '%s' after %d draws",
			projectID,
			maxProjectDNSTokenDraws,
		)
	}

	// Store the reservation on the locked project. A failure here rolls the
	// reservation back with the transaction.
	if status == nil {
		status = &privatev1.ProjectStatus{}
		project.SetStatus(status)
	}
	status.SetDnsToken(reserved)
	updateResponse, err := projects.Update().SetObject(project).Do(ctx)
	if err != nil {
		return "", ConvertDAOErrorToGRPC(err, "update", projectID)
	}
	if stored := updateResponse.GetObject().GetStatus(); !stored.HasDnsToken() || stored.GetDnsToken() != reserved {
		return "", grpcstatus.Errorf(
			grpccodes.Internal,
			"failed to store the DNS token of project with identifier '%s'",
			projectID,
		)
	}
	return reserved, nil
}

// protectProjectDNSToken keeps the DNS token system-owned across project
// updates. A mask that explicitly selects status.dns_token may only repeat
// the stored value; any other set, change or clear is rejected. Updates that
// omit the field, including whole-status replacements, keep the stored value.
func protectProjectDNSToken(mask *fieldmaskpb.FieldMask) PrepareCandidateFunc[*privatev1.Project] {
	explicit := false
	for _, path := range mask.GetPaths() {
		if normalizeFieldMaskPath(path) == "status.dns_token" {
			explicit = true
			break
		}
	}
	return func(_ context.Context, current, candidate *privatev1.Project) error {
		stored := current.GetStatus()
		candidateStatus := candidate.GetStatus()
		if candidateStatus.HasDnsToken() && stored.HasDnsToken() &&
			candidateStatus.GetDnsToken() == stored.GetDnsToken() {
			return nil
		}
		if candidateStatus.HasDnsToken() || explicit {
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"field 'status.dns_token' is assigned by the system and cannot be changed",
			)
		}
		if stored.HasDnsToken() {
			if candidateStatus == nil {
				candidateStatus = &privatev1.ProjectStatus{}
				candidate.SetStatus(candidateStatus)
			}
			candidateStatus.SetDnsToken(stored.GetDnsToken())
		}
		return nil
	}
}
