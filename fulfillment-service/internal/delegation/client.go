/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package delegation

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Client only sends supported unary RPCs. A successful ordinary RPC is not a delegated response:
// if routing is misconfigured, never render its data as a result for the requested tenant.
type Client struct {
	Conn *grpc.ClientConn
	// Set for a CLI invocation; the gateway already forwards the selector in per-request metadata.
	TargetTenant string
}

func (c *Client) Invoke(ctx context.Context, method string, req, resp any, opts ...grpc.CallOption) error {
	if c.TargetTenant != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, TargetKey, c.TargetTenant)
	}
	return UnaryClient(ctx, method, req, resp, c.Conn, func(ctx context.Context, method string, req, resp any, conn *grpc.ClientConn, opts ...grpc.CallOption) error {
		return conn.Invoke(ctx, method, req, resp, opts...)
	}, opts...)
}

// UnaryClient lets the REST gateway use its ordinary generated handler list
// with the same fail-closed transport as the CLI.
func UnaryClient(ctx context.Context, method string, req, resp any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if !isDelegatedRPC(method, true) {
		return status.Error(codes.Unimplemented, "operation not available with a delegated tenant")
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	target, err := Target(md.Get(TargetKey))
	if err != nil {
		return err
	}
	var headers metadata.MD
	// Select the route independently of metadata. Losing the selector must not
	// turn this into an ordinary request on the same address.
	route := "/" + delegatedName(method[1:])
	if err := invoke(ctx, route, req, resp, conn, append(opts, grpc.Header(&headers))...); err != nil {
		return err
	}
	if ack := headers.Get(ReceiptKey); len(ack) != 1 || ack[0] != target {
		// A non-delegated server may already have populated the caller's protobuf.
		if message, ok := resp.(proto.Message); ok {
			proto.Reset(message)
		}
		return status.Error(codes.Unavailable, "endpoint did not confirm the delegated tenant")
	}
	return nil
}

func (c *Client) NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error) {
	return nil, status.Error(codes.Unimplemented, "streaming is not available with a delegated tenant")
}

func (c *Client) Close() error {
	return c.Conn.Close()
}

func RejectStream(context.Context, *grpc.StreamDesc, *grpc.ClientConn, string, grpc.Streamer, ...grpc.CallOption) (grpc.ClientStream, error) {
	return nil, status.Error(codes.Unimplemented, "streaming is not available with a delegated tenant")
}
