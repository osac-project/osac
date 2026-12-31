/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package requestid

import (
	"context"

	"google.golang.org/grpc"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
)

type contextKey int

const contextRequestIDKey contextKey = iota

// NewContext creates a context containing a new server-generated request ID.
func NewContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, contextRequestIDKey, uuid.New())
}

// FromContext returns the request ID, or an empty string if none was initialized.
func FromContext(ctx context.Context) string {
	id, _ := ctx.Value(contextRequestIDKey).(string)
	return id
}

// UnaryServer initializes the request ID before invoking the next interceptor.
func UnaryServer(ctx context.Context, request any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	return handler(NewContext(ctx), request)
}

// StreamServer initializes one request ID for the lifetime of the stream.
func StreamServer(server any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	return handler(server, &serverStream{ServerStream: stream, ctx: NewContext(stream.Context())})
}

type serverStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *serverStream) Context() context.Context {
	return s.ctx
}
