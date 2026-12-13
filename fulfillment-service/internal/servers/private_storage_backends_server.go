/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateStorageBackendsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
}

var _ privatev1.StorageBackendsServer = (*PrivateStorageBackendsServer)(nil)

type PrivateStorageBackendsServer struct {
	privatev1.UnimplementedStorageBackendsServer

	logger     *slog.Logger
	generic    *GenericServer[*privatev1.StorageBackend]
	secretsDao *dao.GenericDAO[*privatev1.Secret]
}

func NewPrivateStorageBackendsServer() *PrivateStorageBackendsServerBuilder {
	return &PrivateStorageBackendsServerBuilder{}
}

func (b *PrivateStorageBackendsServerBuilder) SetLogger(value *slog.Logger) *PrivateStorageBackendsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateStorageBackendsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateStorageBackendsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateStorageBackendsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateStorageBackendsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateStorageBackendsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateStorageBackendsServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used to validate and translate CEL filter
// expressions. This is optional. When unset, the descriptor of this server's own private message type is used.
func (b *PrivateStorageBackendsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateStorageBackendsServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateStorageBackendsServerBuilder) Build() (result *PrivateStorageBackendsServer, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}

	// Create the server early so that we can use its functions to set up other objects:
	s := &PrivateStorageBackendsServer{
		logger: b.logger,
	}

	// Create the generic server:
	s.generic, err = NewGenericServer[*privatev1.StorageBackend]().
		SetLogger(b.logger).
		SetService(privatev1.StorageBackends_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		AddAllowedTenants(auth.SharedTenant).
		Build()
	if err != nil {
		return
	}

	s.secretsDao, err = dao.NewGenericDAO[*privatev1.Secret]().
		SetLogger(b.logger).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		Build()
	if err != nil {
		return
	}

	// Return the server:
	result = s
	return
}

func (s *PrivateStorageBackendsServer) List(ctx context.Context,
	request *privatev1.StorageBackendsListRequest) (response *privatev1.StorageBackendsListResponse, err error) {
	err = s.generic.List(ctx, request, &response)
	return
}

func (s *PrivateStorageBackendsServer) Get(ctx context.Context,
	request *privatev1.StorageBackendsGetRequest) (response *privatev1.StorageBackendsGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

func (s *PrivateStorageBackendsServer) Create(ctx context.Context,
	request *privatev1.StorageBackendsCreateRequest) (response *privatev1.StorageBackendsCreateResponse, err error) {
	if err = normalizeVastStorageBackendEndpoint(request.GetObject()); err != nil {
		return
	}
	err = s.validateStorageBackendCreate(ctx, request.GetObject())
	if err != nil {
		return
	}

	sb := request.GetObject()
	if sb.Status == nil {
		sb.SetStatus(&privatev1.StorageBackendStatus{})
	}
	sb.GetStatus().SetState(privatev1.StorageBackendState_STORAGE_BACKEND_STATE_READY)

	sb.SetId("")

	// StorageBackend is platform-scoped; force tenant to "shared" so all authenticated users can see it.
	if sb.GetMetadata() == nil {
		sb.SetMetadata(&privatev1.Metadata{})
	}
	sb.GetMetadata().SetTenant(auth.SharedTenant)

	err = s.generic.Create(ctx, request, &response)
	return
}

func (s *PrivateStorageBackendsServer) Update(ctx context.Context,
	request *privatev1.StorageBackendsUpdateRequest) (response *privatev1.StorageBackendsUpdateResponse, err error) {
	id := request.GetObject().GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}

	err = s.generic.UpdateWithValidation(ctx, request, &response, s.validateStorageBackendUpdate)
	return
}

func (s *PrivateStorageBackendsServer) Delete(ctx context.Context,
	request *privatev1.StorageBackendsDeleteRequest) (response *privatev1.StorageBackendsDeleteResponse, err error) {
	object, err := s.generic.deleteObject(ctx, request)
	if err != nil {
		return
	}
	response = &privatev1.StorageBackendsDeleteResponse{Object: object}
	return
}

const passwordExclusive = "password and password_secret are mutually exclusive"

func (s *PrivateStorageBackendsServer) validateStorageBackendCreate(ctx context.Context,
	sb *privatev1.StorageBackend) error {

	if sb == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "storage backend is mandatory")
	}
	if sb.GetMetadata() == nil || sb.GetMetadata().GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'metadata.name' is required")
	}
	return s.validateStorageBackendCredentials(ctx, sb.GetSpec())
}

func (s *PrivateStorageBackendsServer) validateStorageBackendUpdate(ctx context.Context,
	candidate, current *privatev1.StorageBackend) error {
	if candidate.GetSpec().GetProvider() != "" && candidate.GetSpec().GetProvider() != current.GetSpec().GetProvider() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.provider' is immutable and cannot be changed from '%s' to '%s'",
			current.GetSpec().GetProvider(), candidate.GetSpec().GetProvider())
	}
	if candidate.GetSpec().GetCspManaged() != current.GetSpec().GetCspManaged() {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.csp_managed' is immutable and cannot be changed")
	}
	spec := candidate.GetSpec()
	if spec.GetEndpoint() != current.GetSpec().GetEndpoint() {
		if err := normalizeVastStorageBackendEndpoint(candidate); err != nil {
			return err
		}
	}
	if err := s.validateStorageBackendCredentials(ctx, spec); err != nil {
		return err
	}
	if spec.GetProvider() == "vast" && !spec.GetCspManaged() &&
		spec.HasCredentials() != current.GetSpec().HasCredentials() {
		return s.checkVastBackendUnused(ctx, current.GetId())
	}
	return nil
}

// normalizeVastStorageBackendEndpoint stores OSAC-managed VAST endpoints as
// host[:port], regardless of whether the caller supplied that form or an
// HTTP(S) URL. AAP constructs HTTPS API URLs from the endpoint, so persisting
// a scheme would otherwise produce a malformed URL such as https://https://….
func normalizeVastStorageBackendEndpoint(sb *privatev1.StorageBackend) error {
	if sb == nil || sb.GetSpec() == nil || sb.GetSpec().GetProvider() != "vast" || sb.GetSpec().GetCspManaged() {
		return nil
	}

	endpoint := sb.GetSpec().GetEndpoint()
	if endpoint == "" {
		return nil
	}

	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.endpoint' must not be blank")
	}

	parseValue := endpoint
	if !strings.Contains(parseValue, "://") {
		parseValue = "//" + parseValue
	}
	parsed, err := url.Parse(parseValue)
	port := ""
	if err == nil {
		port = parsed.Port()
	}
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.ForceQuery ||
		parsed.Fragment != "" || strings.ContainsAny(endpoint, "?#") ||
		(parsed.Scheme != "" && !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) ||
		strings.HasSuffix(parsed.Host, ":") ||
		(port != "" && (portErr != nil || portNumber < 1 || portNumber > 65535)) {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"field 'spec.endpoint' must be an HTTP(S) URL or host:port without user info, path, query, or fragment")
	}

	sb.GetSpec().SetEndpoint(parsed.Host)
	return nil
}

func (s *PrivateStorageBackendsServer) checkVastBackendUnused(ctx context.Context, id string) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return grpcstatus.Error(grpccodes.Internal, "failed to check storage tier references")
	}
	var inUse bool
	err = tx.QueryRow(ctx, `
		select exists (
			select 1 from storage_tier_backends b
			join storage_tiers t on t.id = b.storage_tier_id
			where b.backend_id = $1 and t.deletion_timestamp = 'epoch'
		)`, id).Scan(&inUse)
	if err != nil {
		s.logger.ErrorContext(ctx, "Failed to check storage tier references", slog.Any("error", err))
		return grpcstatus.Error(grpccodes.Internal, "failed to check storage tier references")
	}
	if inUse {
		return grpcstatus.Error(grpccodes.FailedPrecondition,
			"cannot add or remove backend credentials while a storage tier references this VAST backend")
	}
	return nil
}

func (s *PrivateStorageBackendsServer) validateStorageBackendCredentials(ctx context.Context,
	spec *privatev1.StorageBackendSpec) error {
	creds := spec.GetCredentials()
	if creds != nil || (!spec.GetCspManaged() && spec.GetProvider() != "vast") {
		if err := s.validatePasswordExactlyOne(creds); err != nil {
			return err
		}
	}
	return s.validatePasswordSecret(ctx, creds)
}

func credentialsPasswordSet(creds *privatev1.StorageBackendCredentials) bool {
	return creds.GetPassword() != ""
}

func credentialsPasswordSecretSet(creds *privatev1.StorageBackendCredentials) bool {
	return creds.GetPasswordSecret() != nil
}

func (s *PrivateStorageBackendsServer) validatePasswordExactlyOne(
	creds *privatev1.StorageBackendCredentials) error {
	if creds == nil {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "field 'spec.credentials' is required")
	}
	hasPassword := credentialsPasswordSet(creds)
	hasSecret := credentialsPasswordSecretSet(creds)
	if hasPassword && hasSecret {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, passwordExclusive)
	}
	if !hasPassword && !hasSecret {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"exactly one of password or password_secret must be set")
	}
	return nil
}

func (s *PrivateStorageBackendsServer) validatePasswordSecret(ctx context.Context,
	creds *privatev1.StorageBackendCredentials) error {
	if creds == nil {
		return nil
	}
	ref := creds.GetPasswordSecret()
	if ref == nil {
		return nil
	}
	if ref.GetId() == "" && ref.GetName() == "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "password_secret must specify id or name")
	}
	resolved, err := resolveSecretReferenceOfType(ctx, s.logger, s.secretsDao, ref,
		"password_secret", privatev1.SecretType_SECRET_TYPE_VALUE)
	if err != nil {
		return err
	}
	resolvedRef := &privatev1.SecretLocalReference{}
	resolvedRef.SetId(resolved.ID)
	resolvedRef.SetName(resolved.Name)
	creds.SetPasswordSecret(resolvedRef)
	return nil
}
