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
	"log/slog"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// PrivateSelfSubjectRulesReviewsServer exposes the private rules review RPC until rule evaluation is implemented.
type PrivateSelfSubjectRulesReviewsServer struct {
	privatev1.UnimplementedSelfSubjectRulesReviewsServer
}

var _ publicv1.SelfSubjectRulesReviewsServer = (*SelfSubjectRulesReviewsServer)(nil)
var _ privatev1.SelfSubjectRulesReviewsServer = (*PrivateSelfSubjectRulesReviewsServer)(nil)

// SelfSubjectRulesReviewsServer wraps the private rules review service for public API callers.
type SelfSubjectRulesReviewsServer struct {
	publicv1.UnimplementedSelfSubjectRulesReviewsServer

	private   privatev1.SelfSubjectRulesReviewsServer
	outMapper *GenericMapper[*privatev1.SelfSubjectRulesReview, *publicv1.SelfSubjectRulesReview]
}

func NewSelfSubjectRulesReviewsServer(
	logger *slog.Logger, privateServer privatev1.SelfSubjectRulesReviewsServer,
) (*SelfSubjectRulesReviewsServer, error) {
	outMapper, err := NewGenericMapper[*privatev1.SelfSubjectRulesReview, *publicv1.SelfSubjectRulesReview]().
		SetLogger(logger).
		Build()
	if err != nil {
		return nil, err
	}
	return &SelfSubjectRulesReviewsServer{private: privateServer, outMapper: outMapper}, nil
}

func (s *SelfSubjectRulesReviewsServer) Create(
	ctx context.Context, request *publicv1.SelfSubjectRulesReviewsCreateRequest,
) (*publicv1.SelfSubjectRulesReviewsCreateResponse, error) {
	// The tenant is the only client input. In particular, status is server-owned.
	privateRequest := &privatev1.SelfSubjectRulesReviewsCreateRequest{
		Object: &privatev1.SelfSubjectRulesReview{
			Metadata: &privatev1.Metadata{Tenant: request.GetObject().GetMetadata().GetTenant()},
		},
	}
	privateResponse, err := s.private.Create(ctx, privateRequest)
	if err != nil {
		return nil, err
	}
	object := &publicv1.SelfSubjectRulesReview{}
	if err := s.outMapper.Copy(ctx, privateResponse.GetObject(), object); err != nil {
		return nil, err
	}
	return &publicv1.SelfSubjectRulesReviewsCreateResponse{Object: object}, nil
}
