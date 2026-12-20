// Package management provides a backend-agnostic interface to the bare metal
// host-management plane.
package management

import (
	"context"
	"errors"
	"fmt"
)

var ErrTransitioning = errors.New("power state transition already in progress")

type PowerState string

const (
	PowerOn  PowerState = "power on"
	PowerOff PowerState = "power off"
)

type PowerStatus struct {
	State           PowerState
	IsTransitioning bool
	// PendingChange reports an accepted provider-side power change that is
	// not yet reflected in the observed state. Nil when the backend cannot
	// report queued work; the observation alone is then the signal.
	PendingChange *bool
}

type Config struct {
	Name    string         `json:"name"`
	Type    string         `json:"type"`
	Options map[string]any `json:"options"`
}

type Client interface {
	GetPowerState(ctx context.Context, hostID string) (*PowerStatus, error)
	SetPowerState(ctx context.Context, hostID string, target PowerState) error
	TriggerRestart(ctx context.Context, hostID string) error
	IsRestartComplete(ctx context.Context, hostID string) (bool, error)
	// Capabilities returns the provider's capabilities.
	Capabilities() ProviderCapabilities
}

type NewClientFunc func(ctx context.Context, cfg *Config) (Client, error)

var newClientFuncs = make(map[string]NewClientFunc)

func NewClient(ctx context.Context, cfg *Config) (Client, error) {
	if cfg == nil {
		return nil, fmt.Errorf("management backend configuration is required")
	}
	fn, ok := newClientFuncs[cfg.Type]
	if !ok {
		return nil, fmt.Errorf("unsupported management backend type: %q", cfg.Type)
	}
	return fn(ctx, cfg)
}
