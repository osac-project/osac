package mcpserver

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type writeRequestIDContextKey struct{}

type writeResult struct {
	RequestID        string `json:"request_id"`
	originalGRPCCode string `json:"-"`
}

func (result *writeResult) setRequestID(requestID string) {
	result.RequestID = requestID
}

func (result *writeResult) setOriginalGRPCCode(grpcCode string) {
	result.originalGRPCCode = grpcCode
}

func (result writeResult) immediateGRPCCode() string {
	return result.originalGRPCCode
}

func withWriteDiagnostics[In any, Out any](
	logger *slog.Logger, toolName string, handler mcp.ToolHandlerFor[In, Out],
) mcp.ToolHandlerFor[In, Out] {
	return func(
		ctx context.Context, request *mcp.CallToolRequest, input In,
	) (*mcp.CallToolResult, Out, error) {
		requestID, ok := writeRequestIDFromContext(ctx)
		if !ok {
			requestID = uuid.NewString()
		}
		started := time.Now()
		result, output, err := handler(ctx, request, input)
		if err != nil {
			err = writeToolError(err, requestID)
		} else {
			setWriteRequestID(&output, requestID)
		}
		logWriteDiagnostic(ctx, logger, requestID, toolName, started, err, output)
		return result, output, err
	}
}

func withWriteRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, writeRequestIDContextKey{}, requestID)
}

func writeRequestIDFromContext(ctx context.Context) (string, bool) {
	requestID, ok := ctx.Value(writeRequestIDContextKey{}).(string)
	return requestID, ok
}

func logWriteDiagnostic(
	ctx context.Context,
	logger *slog.Logger,
	requestID, toolName string,
	started time.Time,
	err error,
	output any,
) {
	if logger == nil {
		return
	}
	logger.Log(
		context.WithoutCancel(ctx),
		slog.LevelInfo,
		"MCP write result",
		slog.String("request_id", requestID),
		slog.String("tool", toolName),
		slog.String("action", writeAction(toolName)),
		slog.Time("timestamp", started),
		slog.Duration("duration", time.Since(started)),
		slog.String("grpc_code", writeOutcomeGRPCCode(err, output)),
	)
}

func writeOutcomeGRPCCode(err error, output any) string {
	if result, ok := output.(interface {
		immediateGRPCCode() string
	}); ok && result.immediateGRPCCode() != "" {
		return result.immediateGRPCCode()
	}
	return writeGRPCCode(err)
}

func setOriginalGRPCCode(err error, grpcCode string) {
	var envelope *toolError
	if errors.As(err, &envelope) {
		envelope.OriginalGRPCCode = grpcCode
	}
}

func (r typedToolRegistry) writeDiagnosticsMiddleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			call, ok := req.(*mcp.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}
			if _, write := r.writeTools[call.Params.Name]; !write {
				return next(ctx, method, req)
			}
			requestID := uuid.NewString()
			started := time.Now()
			result, err := next(withWriteRequestID(ctx, requestID), method, req)
			if err != nil {
				return result, err
			}
			toolResult, ok := result.(*mcp.CallToolResult)
			if !ok || !toolResult.IsError {
				return result, err
			}
			var envelope *toolError
			if errors.As(toolResult.GetError(), &envelope) {
				return result, err
			}
			envelope = safeInvalidRequestError(toolResult.GetError())
			envelope.RequestID = requestID
			envelope.OriginalGRPCCode = codes.InvalidArgument.String()
			toolResult.Content = []mcp.Content{&mcp.TextContent{Text: envelope.Error()}}
			logWriteDiagnostic(ctx, r.logger, requestID, call.Params.Name, started, envelope, nil)
			return toolResult, nil
		}
	}
}

func setWriteRequestID(output any, requestID string) {
	if setter, ok := output.(interface {
		setRequestID(string)
	}); ok {
		setter.setRequestID(requestID)
	}
}

func writeToolError(err error, requestID string) error {
	var envelope *toolError
	if errors.As(err, &envelope) {
		envelope.RequestID = requestID
		return envelope
	}
	envelope = newToolError(
		"upstream_failure", "Unknown", "The OSAC request failed.", false,
	)
	envelope.RequestID = requestID
	return envelope
}

func writeGRPCCode(err error) string {
	if err == nil {
		return codes.OK.String()
	}
	var envelope *toolError
	if errors.As(err, &envelope) {
		if envelope.OriginalGRPCCode != "" {
			return envelope.OriginalGRPCCode
		}
		return envelope.GRPCCode
	}
	return status.Code(err).String()
}

func writeAction(toolName string) string {
	return strings.SplitN(toolName, "_", 2)[0]
}
