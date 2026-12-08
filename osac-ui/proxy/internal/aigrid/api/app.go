// Package api wires HTTP routes, middleware and handlers.
package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/osac/proxy/internal/aigrid/backend"
	"github.com/osac/proxy/internal/aigrid/config"
	"github.com/osac/proxy/internal/aigrid/identity"
	"github.com/osac/proxy/internal/aigrid/oidc"
	"github.com/osac/proxy/internal/aigrid/perses"
	"github.com/osac/proxy/internal/aigrid/relay"
)

// Version is set at build time with -ldflags "-X ...api.Version=<v>".
var Version = "dev"

// APIPrefix is the path prefix for JSON endpoints.
const APIPrefix = "/api/v1"

// App holds the dependencies shared by all handlers.
type App struct {
	cfg     config.Config
	logger  *slog.Logger
	backend *backend.Client
	oidc    *oidc.Validator
	perses  *perses.Relay
	connect *relay.Relay
}

// NewApp assembles the relay and initializes OSAC OIDC validation.
func NewApp(cfg config.Config, logger *slog.Logger, client *backend.Client, connect *relay.Relay, monitoring *perses.Relay) (*App, error) {
	validator, err := oidc.New(context.Background(), oidc.Config{
		IssuerURL: cfg.OIDCIssuerURL,
		ClientID:  cfg.OIDCClientID,
		CAFile:    cfg.OIDCCAFile,
	})
	if err != nil {
		return nil, fmt.Errorf("configure AI Grid authentication: %w", err)
	}
	return &App{cfg: cfg, logger: logger, backend: client, oidc: validator, connect: connect, perses: monitoring}, nil
}

// Handler wires health probes and routes protected by the OSAC session.
func (a *App) Handler() http.Handler {
	authenticate := a.requireOIDCIdentity
	authorize := a.requireOSACAdmin
	api := http.NewServeMux()
	a.registerRoutes(api)

	root := http.NewServeMux()
	root.HandleFunc("GET /healthcheck", a.healthcheck)
	root.HandleFunc("GET /readyz", a.readyz)
	root.Handle(APIPrefix+"/", authenticate(authorize(api)))
	// The Monitoring page's Perses calls use the same caller checks as the API.
	root.Handle(perses.Prefix+"/", authenticate(authorize(http.HandlerFunc(a.relayPerses))))

	// Connect paths have no trailing slash, so route them before ServeMux.
	connect := authenticate(authorize(http.HandlerFunc(a.relayConnect)))
	routes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if relay.Handles(r.URL.Path) {
			connect.ServeHTTP(w, r)
			return
		}
		root.ServeHTTP(w, r)
	})
	return a.recoverPanic(a.logRequests(compress(routes)))
}

// relayPerses forwards an allowed Perses call with the caller's own token (perses.Relay decides
// which calls are allowed). Without a Perses server configured, Monitoring is off.
func (a *App) relayPerses(w http.ResponseWriter, r *http.Request) {
	if a.perses == nil {
		perses.WriteError(w, http.StatusNotFound, "monitoring is not configured on this console")
		return
	}
	id, _ := identity.FromContext(r.Context())
	a.perses.ServeHTTP(w, r.WithContext(perses.WithToken(r.Context(), id.Token())))
}

// relayConnect forwards a Connect call to the backend with the caller's identity (relay.Relay
// decides which calls pass).
func (a *App) relayConnect(w http.ResponseWriter, r *http.Request) {
	if a.connect == nil {
		relay.WriteError(w, http.StatusNotFound, "the Connect relay is not configured on this console")
		return
	}
	a.connect.ServeHTTP(w, r)
}
