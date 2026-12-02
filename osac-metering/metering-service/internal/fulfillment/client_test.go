/*
Copyright (c) 2026 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
compliance with the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package fulfillment

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type assignmentServer struct {
	privatev1.UnimplementedTenantBillingAssignmentsServer
	tenantID string
	token    string
	err      error
}

func (s *assignmentServer) GetActiveBillingAssignment(_ context.Context,
	request *privatev1.TenantBillingAssignmentsGetActiveBillingAssignmentRequest) (
	*privatev1.TenantBillingAssignmentsGetActiveBillingAssignmentResponse, error) {
	s.tenantID = request.GetTenantId()
	if s.err != nil {
		return nil, s.err
	}
	return privatev1.TenantBillingAssignmentsGetActiveBillingAssignmentResponse_builder{
		ExternalBillingAccountId: s.token,
	}.Build(), nil
}

func newTestClient(t *testing.T, server *assignmentServer) *Client {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	grpcServer := grpc.NewServer()
	privatev1.RegisterTenantBillingAssignmentsServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(func() {
		grpcServer.Stop()
		_ = listener.Close()
	})
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("creating test connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return newClient(conn)
}

func TestGetActiveBillingAssignmentReturnsTokenAndTenant(t *testing.T) {
	server := &assignmentServer{token: "external-token"}
	client := newTestClient(t, server)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := client.GetActiveBillingAssignment(ctx, "tenant-a")
	if err != nil {
		t.Fatalf("reading assignment: %v", err)
	}
	if got != "external-token" {
		t.Fatalf("external billing account id = %q, want external-token", got)
	}
	if server.tenantID != "tenant-a" {
		t.Fatalf("requested tenant = %q, want tenant-a", server.tenantID)
	}
}

func TestGetActiveBillingAssignmentOmitsNotFound(t *testing.T) {
	client := newTestClient(t, &assignmentServer{err: status.Error(codes.NotFound, "no assignment")})

	got, err := client.GetActiveBillingAssignment(context.Background(), "tenant-a")
	if err != nil {
		t.Fatalf("NOT_FOUND must be an omitted value, got %v", err)
	}
	if got != "" {
		t.Fatalf("external billing account id = %q, want empty", got)
	}
}

func TestGetActiveBillingAssignmentSanitizesReadErrors(t *testing.T) {
	client := newTestClient(t, &assignmentServer{
		err: status.Error(codes.Unavailable, "external-token must not be logged"),
	})

	got, err := client.GetActiveBillingAssignment(context.Background(), "tenant-a")
	if err == nil || got != "" {
		t.Fatalf("failed read = (%q, %v), want an empty value and error", got, err)
	}
	if strings.Contains(err.Error(), "external-token") {
		t.Fatalf("read error exposed a token: %v", err)
	}
}

func TestNewClientAllowsNoOptionalConnection(t *testing.T) {
	client, err := NewClient(Config{})
	if err != nil || client != nil {
		t.Fatalf("unconfigured optional client = (%v, %v), want (nil, nil)", client, err)
	}
}

func TestNewClientIgnoresIdentityDefaultsUntilConnectionIsConfigured(t *testing.T) {
	client, err := NewClient(Config{ClientID: "osac-metering", CACertFile: "/unused/without-connection"})
	if err != nil || client != nil {
		t.Fatalf("identity defaults without a connection = (%v, %v), want (nil, nil)", client, err)
	}
}
