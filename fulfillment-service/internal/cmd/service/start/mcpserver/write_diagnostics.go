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

type writeResult struct {
	RequestID string `json:"request_id"`
}

func (result *writeResult) setRequestID(requestID string) {
	result.RequestID = requestID
}

func withWriteDiagnostics[In any, Out any](
	logger *slog.Logger, toolName string, handler mcp.ToolHandlerFor[In, Out],
) mcp.ToolHandlerFor[In, Out] {
	return func(
		ctx context.Context, request *mcp.CallToolRequest, input In,
	) (*mcp.CallToolResult, Out, error) {
		requestID := uuid.NewString()
		started := time.Now()
		result, output, err := handler(ctx, request, input)
		if err != nil {
			err = writeToolError(err, requestID)
		} else {
			setWriteRequestID(&output, requestID)
		}
		if logger != nil {
			logger.Log(
				ctx,
				slog.LevelInfo,
				"MCP write result",
				slog.String("request_id", requestID),
				slog.String("tool", toolName),
				slog.String("action", writeAction(toolName)),
				slog.Time("timestamp", started),
				slog.Duration("duration", time.Since(started)),
				slog.String("grpc_code", writeGRPCCode(err)),
			)
		}
		return result, output, err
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
		return envelope.GRPCCode
	}
	return status.Code(err).String()
}

func writeAction(toolName string) string {
	return strings.SplitN(toolName, "_", 2)[0]
}
