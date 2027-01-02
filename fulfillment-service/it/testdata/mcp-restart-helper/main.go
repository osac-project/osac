/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/service/start/mcpserver"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	caPool, err := trust.NewCertPool().
		SetLogger(logger).
		AddSystemFiles(true).
		AddFiles(strings.Split(os.Getenv("MCP_CA_FILES"), ",")...).
		Build()
	if err != nil {
		logger.Error("failed to load CA pool", "error", err)
		os.Exit(1)
	}
	jwksCache, err := auth.NewJwksCache().
		SetLogger(logger).
		SetCaPool(caPool).
		AddIssuers(os.Getenv("MCP_ISSUER")).
		Build()
	if err != nil {
		logger.Error("failed to create JWKS cache", "error", err)
		os.Exit(1)
	}
	validator, err := auth.NewJwtValidator().
		SetLogger(logger).
		SetJwksCache(jwksCache).
		SetExpirationLeeway(5 * time.Second).
		Build()
	if err != nil {
		logger.Error("failed to create JWT validator", "error", err)
		os.Exit(1)
	}
	grpcClient, err := network.NewGrpcClient().
		SetLogger(logger).
		SetCaPool(caPool).
		SetAddress(os.Getenv("MCP_GRPC_ADDRESS")).
		SetUserAgent("fulfillment-mcp-restart-helper").
		Build()
	if err != nil {
		logger.Error("failed to create gRPC client", "error", err)
		os.Exit(1)
	}
	defer func() { _ = grpcClient.Close() }()
	handler, err := mcpserver.NewHandler(
		mcpserver.NewServerDeps(grpcClient),
		validator,
		"",
		"",
		mcpserver.TokenExchangerFunc(func(_ context.Context, subjectToken string, _ *jwt.Token) (string, error) {
			return subjectToken, nil
		}),
	)
	if err != nil {
		logger.Error("failed to create MCP handler", "error", err)
		os.Exit(1)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logger.Error("failed to listen", "error", err)
		os.Exit(1)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			logger.Error("MCP server failed", "error", err)
			os.Exit(1)
		}
	}()
	if _, err := os.Stdout.WriteString("READY http://" + listener.Addr().String() + "\n"); err != nil {
		logger.Error("failed to write readiness message", "error", err)
		os.Exit(1)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	<-signals
	shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownContext)
}
