/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package requestid

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

func TestUnaryServerInitializesFreshRequestIDs(t *testing.T) {
	require.Empty(t, FromContext(context.Background()))
	parent, cancel := context.WithCancel(NewContext(context.Background()))
	defer cancel()
	parentID := FromContext(parent)
	request, response := new(int), new(int)
	handlerErr := errors.New("handler error")
	seen := map[string]bool{parentID: true}

	for range 2 {
		got, err := UnaryServer(parent, request, &grpc.UnaryServerInfo{},
			func(ctx context.Context, req any) (any, error) {
				id := FromContext(ctx)
				require.NotEmpty(t, id)
				require.False(t, seen[id], "each request has a fresh ID")
				seen[id] = true
				require.Equal(t, id, FromContext(ctx))
				require.Equal(t, parent.Done(), ctx.Done())
				require.Same(t, request, req)
				return response, handlerErr
			})
		require.Same(t, response, got)
		require.ErrorIs(t, err, handlerErr)
	}
	require.Equal(t, parentID, FromContext(parent), "the parent context is unchanged")
}

func TestStreamServerInitializesFreshRequestIDs(t *testing.T) {
	parent := NewContext(context.Background())
	parentID := FromContext(parent)
	stream := &testStream{ctx: parent}
	server, message := new(int), new(int)
	handlerErr := errors.New("handler error")
	seen := map[string]bool{parentID: true}

	for range 2 {
		err := StreamServer(server, stream, &grpc.StreamServerInfo{},
			func(gotServer any, gotStream grpc.ServerStream) error {
				require.Same(t, server, gotServer)
				id := FromContext(gotStream.Context())
				require.NotEmpty(t, id)
				require.False(t, seen[id])
				seen[id] = true
				require.NoError(t, gotStream.SendMsg(message))
				require.Equal(t, id, FromContext(gotStream.Context()), "the stream keeps one ID")
				return handlerErr
			})
		require.ErrorIs(t, err, handlerErr)
		require.Same(t, message, stream.sent)
	}
	require.Equal(t, parentID, FromContext(stream.Context()))
}

type testStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent any
}

func (s *testStream) Context() context.Context {
	return s.ctx
}

func (s *testStream) SendMsg(message any) error {
	s.sent = message
	return nil
}
