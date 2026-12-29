/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package restgateway

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Dispatch without rewriting or redirecting a malformed delegated request onto the ordinary API.
func withDelegatedRoutes(ctx context.Context, ordinary http.Handler, conn *grpc.ClientConn) (http.Handler, error) {
	delegated, err := NewDelegatedHandler(ctx, conn)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/delegated/") {
			delegated.ServeHTTP(w, r)
			return
		}
		ordinary.ServeHTTP(w, r)
	}), nil
}

// NewDelegatedHandler serves the delegated prefix using only the supplied delegated connection.
func NewDelegatedHandler(ctx context.Context, conn *grpc.ClientConn) (http.Handler, error) {
	if conn == nil {
		return nil, errors.New("delegated gRPC connection is required")
	}
	mux := runtime.NewServeMux(
		gatewayMarshalerOption(),
		runtime.WithDisableHTTPMethodOverride(),
		runtime.WithDisablePathLengthFallback(),
		runtime.WithIncomingHeaderMatcher(func(key string) (string, bool) {
			// grpc-gateway forwards Authorization itself. Do not forward arbitrary Grpc-Metadata-* aliases.
			return delegation.TargetKey, strings.EqualFold(key, delegation.TargetKey)
		}),
	)
	client := &delegation.Client{Conn: conn}
	if err := publicv1.RegisterComputeInstancesHandlerClient(ctx, mux, publicv1.NewComputeInstancesClient(client)); err != nil {
		return nil, err
	}
	if err := publicv1.RegisterSelfSubjectAccessReviewsHandlerClient(ctx, mux, publicv1.NewSelfSubjectAccessReviewsClient(client)); err != nil {
		return nil, err
	}
	return http.StripPrefix("/delegated", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := delegation.Target(r.Header.Values(delegation.TargetKey))
		if err == nil && len(r.Header.Values("Grpc-Metadata-"+delegation.TargetKey)) != 0 {
			err = status.Error(codes.InvalidArgument, "use only the canonical target tenant header")
		}
		if err != nil {
			_, outbound := runtime.MarshalerForRequest(mux, r)
			runtime.HTTPError(r.Context(), mux, outbound, w, r, err)
			return
		}
		if r.Method == http.MethodGet || (r.Method == http.MethodPost && r.URL.Path == "/api/fulfillment/v1/self_subject_access_reviews") {
			mux.ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})), nil
}
