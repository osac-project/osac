/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/secretapi"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	accessToken = "bmf-integration-access-token"
	issuerPath  = "/realms/osac"
	tokenPath   = issuerPath + "/protocol/openid-connect/token"
)

type response struct {
	DeviceID int    `json:"deviceID"`
	Username string `json:"username"`
	Password string `json:"password"`
	Failure  string `json:"failure"`
}

type requestCounts struct {
	List int `json:"list"`
	Get  int `json:"get"`
}

type fixture struct {
	privatev1.UnimplementedSecretsServer

	mu       sync.Mutex
	response response
	counts   requestCounts
}

func (r response) secret() privatev1.Secret_builder {
	return privatev1.Secret_builder{
		Id: fmt.Sprintf("fixture-%d", r.DeviceID),
		Metadata: privatev1.Metadata_builder{
			Tenant: "system",
			Labels: map[string]string{r.label(): "true"},
		}.Build(),
	}
}

func (r response) label() string {
	return fmt.Sprintf("osac.openshift.io/netbox-device-%d", r.DeviceID)
}

func (f *fixture) List(ctx context.Context, req *privatev1.SecretsListRequest) (*privatev1.SecretsListResponse, error) {
	f.mu.Lock()
	result := f.response
	f.counts.List++
	f.mu.Unlock()

	if result.DeviceID == 0 || req.GetFilter() != string(secretapi.FilterByTenantAndLabel("system", result.label())) ||
		result.Failure == "missing" {
		return &privatev1.SecretsListResponse{}, nil
	}
	if result.Failure == "timeout" {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	item := result.secret()
	return privatev1.SecretsListResponse_builder{Size: 1, Total: 1, Items: []*privatev1.Secret{item.Build()}}.Build(), nil
}

func (f *fixture) Get(_ context.Context, req *privatev1.SecretsGetRequest) (*privatev1.SecretsGetResponse, error) {
	f.mu.Lock()
	result := f.response
	f.counts.Get++
	f.mu.Unlock()

	item := result.secret()
	if result.DeviceID == 0 || result.Failure == "missing" || req.GetId() != item.Id {
		return nil, status.Error(codes.NotFound, "fixture Secret not found")
	}
	if result.Failure == "error" {
		return nil, status.Error(codes.Internal, "fixture Secret API failure")
	}
	item.Data = map[string][]byte{"username": []byte(result.Username), "password": []byte(result.Password)}
	return privatev1.SecretsGetResponse_builder{Object: item.Build()}.Build(), nil
}

type installationSettings struct {
	privatev1.UnimplementedInstallationSettingsServer
}

func (installationSettings) Get(context.Context, *privatev1.InstallationSettingsGetRequest) (*privatev1.InstallationSettingsGetResponse, error) {
	// Match the NetBox Kind profile's networking.provisioningEnabled value.
	return privatev1.InstallationSettingsGetResponse_builder{NetworkingProvisioningEnabled: false}.Build(), nil
}

func (f *fixture) adminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("PUT /response", func(w http.ResponseWriter, r *http.Request) {
		var next response
		if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
			http.Error(w, "invalid fixture response", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.response, f.counts = next, requestCounts{}
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /requests", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		counts := f.counts
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(counts)
	})
	return mux
}

func requireBearer(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	values := metadata.ValueFromIncomingContext(ctx, "authorization")
	if len(values) != 1 || values[0] != "Bearer "+accessToken {
		return nil, status.Error(codes.Unauthenticated, "bearer token is required")
	}
	return handler(ctx, req)
}

func oidcHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+issuerPath+"/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		origin := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":         origin + issuerPath,
			"token_endpoint": origin + tokenPath,
		})
	})
	mux.HandleFunc("POST "+tokenPath, func(w http.ResponseWriter, r *http.Request) {
		id, password, ok := r.BasicAuth()
		if !ok || id == "" || password == "" || r.FormValue("grant_type") != "client_credentials" {
			http.Error(w, "client credentials are required", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": accessToken, "token_type": "Bearer", "expires_in": 3600,
		})
	})
	return mux
}

func main() {
	tls, err := credentials.NewServerTLSFromFile("/tls/tls.crt", "/tls/tls.key")
	if err != nil {
		log.Fatalf("load fixture TLS certificate: %v", err)
	}
	listener, err := net.Listen("tcp", ":8443")
	if err != nil {
		log.Fatalf("listen for Secret API requests: %v", err)
	}
	f := &fixture{}
	grpcServer := grpc.NewServer(grpc.Creds(tls), grpc.UnaryInterceptor(requireBearer))
	privatev1.RegisterSecretsServer(grpcServer, f)
	privatev1.RegisterInstallationSettingsServer(grpcServer, installationSettings{})
	go func() {
		log.Fatal(grpcServer.Serve(listener))
	}()

	oauth := &http.Server{Addr: ":8444", Handler: oidcHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Fatal(oauth.ListenAndServeTLS("/tls/tls.crt", "/tls/tls.key"))
	}()

	admin := &http.Server{Addr: ":8080", Handler: f.adminHandler(), ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(admin.ListenAndServe())
}
