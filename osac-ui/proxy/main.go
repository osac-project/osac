package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac/proxy/auth"
	"github.com/osac/proxy/bridge"
	"github.com/osac/proxy/config"
	"github.com/osac/proxy/grid"
	proxylog "github.com/osac/proxy/log"
	proxymiddleware "github.com/osac/proxy/middleware"
	"github.com/osac/proxy/server"
)

func main() {
	log := proxylog.InitLogs()

	if config.FulfillmentApiUrl == "" {
		log.Fatal("FULFILLMENT_API_URL is required")
	}
	if config.OIDCClientID == "" {
		log.Warn("OIDC_CLIENT_ID is not set — OIDC login endpoints will be unavailable")
	}

	tlsConfig, err := bridge.GetTlsConfig()
	if err != nil {
		log.WithError(err).Fatal("Failed to get TLS configuration")
	}

	oidcTLSConfig, err := bridge.GetOIDCTlsConfig()
	if err != nil {
		log.WithError(err).Fatal("Failed to get OIDC TLS configuration")
	}

	authHandler := &auth.Handler{
		ClientID:              config.OIDCClientID,
		BaseUIURL:             config.BaseUIURL,
		FulfillmentAPIURL:     config.FulfillmentApiUrl,
		FulfillmentHTTPClient: newHTTPClient(tlsConfig),
		OIDCHTTPClient:        newHTTPClient(oidcTLSConfig),
	}

	compressor := middleware.NewCompressor(5)
	compressor.SetEncoder("br", func(w io.Writer, level int) io.Writer {
		return brotli.NewWriterLevel(w, level)
	})

	router := chi.NewRouter()
	router.Use(middleware.RequestID)
	router.Use(middleware.Recoverer)
	router.Use(middleware.Logger)
	router.Use(compressor.Handler)

	router.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{"status": "ok"}); err != nil {
			log.WithError(err).Warn("failed to write /health response")
			return
		}
	})
	router.Get("/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{"status": "ready"}); err != nil {
			log.WithError(err).Warn("failed to write /ready response")
			return
		}
	})

	// Auth endpoints — only available when OIDC_CLIENT_ID is configured.
	if config.OIDCClientID != "" {
		router.Get("/api/login", authHandler.GetLogin)
		router.Post("/api/login", authHandler.PostLogin)
		router.Get("/api/login/info", authHandler.GetLoginInfo)
		router.Get("/api/login/refresh", authHandler.GetLoginRefresh)
		router.Post("/api/logout", authHandler.PostLogout)
	}

	grpcTarget, err := config.FulfillmentGrpcTarget()
	if err != nil {
		log.WithError(err).Fatal("Failed to resolve gRPC target from FULFILLMENT_API_URL")
	}

	// Console WebSocket uses the console-ticket cookie (browser cannot set Authorization).
	// Do not run Auth middleware here: it injects the OIDC access token as Bearer, and
	// console-proxy prefers Authorization over the cookie, causing 401 invalid ticket.
	if config.FulfillmentApiUrl != "" {
		consoleWSHandler, err := bridge.NewConsoleWebSocketProxy(config.FulfillmentApiUrl, tlsConfig)
		if err != nil {
			log.WithError(err).Fatal("Failed to create console WebSocket proxy")
		}
		router.Handle(
			"/api/fulfillment/v1/console_sessions/connect",
			proxymiddleware.ConsoleWebSocketAuth(config.BaseUIURL)(consoleWSHandler),
		)
		log.Info("Console WebSocket proxy enabled")

		router.Post("/api/console-ticket/clear", bridge.NewClearConsoleTicketCookieHandler())
	}

	if grpcTarget != "" {
		var reflectionToken string
		if config.OIDCServiceClientID != "" && config.OIDCServiceClientSecret != "" {
			if config.OIDCIssuerURL == "" {
				log.Fatal("OIDC_ISSUER_URL is required when OIDC_SERVICE_CLIENT_ID and OIDC_SERVICE_CLIENT_SECRET are set")
			}
			tr, err := auth.ClientCredentialsToken(
				config.OIDCIssuerURL,
				config.OIDCServiceClientID,
				config.OIDCServiceClientSecret,
				newHTTPClient(oidcTLSConfig),
			)
			if err != nil {
				log.WithError(err).Fatal("Failed to fetch service account token for gRPC reflection")
			}
			reflectionToken = tr.AccessToken
		}

		connectHandler, err := bridge.NewConnectJSONProxy(grpcTarget, tlsConfig, reflectionToken)
		if err != nil {
			if reflectionToken == "" && status.Code(err) == codes.Unauthenticated {
				log.WithError(err).Fatal(
					"gRPC reflection requires authentication; set OIDC_ISSUER_URL, " +
						"OIDC_SERVICE_CLIENT_ID, and OIDC_SERVICE_CLIENT_SECRET",
				)
			}
			log.WithError(err).Fatal("Failed to create Connect JSON proxy")
		}
		router.Group(func(r chi.Router) {
			r.Use(proxymiddleware.Auth)
			strippedConnect := http.StripPrefix("/api/fulfillment", connectHandler)
			// The console-ticket must never reach the browser as a JS-readable
			// value (see bridge.WrapConsoleSessionCreate) — chi matches this
			// literal path ahead of the /* wildcard below regardless of
			// registration order.
			r.Handle(
				"/api/fulfillment/osac.public.v1.ConsoleSessions/Create",
				bridge.WrapConsoleSessionCreate(strippedConnect),
			)
			r.Handle("/api/fulfillment/*", strippedConnect)
		})
		log.Info("Connect JSON proxy enabled")
	}

	// Per-grid single-login routes — only available when GRIDS_CONFIG_FILE is
	// configured with at least one AI Grid hub.
	if config.GridsConfigFile != "" {
		grids, err := grid.LoadConfig(config.GridsConfigFile)
		if err != nil {
			log.WithError(err).Fatal("Failed to load grids config")
		}
		if len(grids) > 0 {
			gridTLSConfig, err := newGridTLSConfig()
			if err != nil {
				log.WithError(err).Fatal("Failed to get grids TLS configuration")
			}
			gridClient := newHTTPClient(gridTLSConfig)
			// The client's 15 s Timeout applies only to token exchange;
			// forwarded console requests use the bare Transport on purpose
			// (a console session must not die mid-stream).
			gridHandler := &grid.Handler{
				Grids:          grids,
				BaseUIURL:      config.BaseUIURL,
				HTTPClient:     gridClient,
				ProxyTransport: gridClient.Transport,
				Cache:          grid.NewTokenCache(),
			}
			// Grid handlers enforce their own session check. They are not
			// wrapped in proxymiddleware.Auth: that middleware only injects a
			// Bearer header for fulfillment and does not verify JWTs either.
			// Hub-token cache entries are keyed by sha256(access_token) so a
			// forged preferred_username cannot steal another session's token
			// (see grid.Handler.sessionKey).
			router.Route("/api/grids", func(r chi.Router) {
				r.Get("/", gridHandler.List)
				r.Get("/{gridID}/login", gridHandler.Login)
				r.Get("/{gridID}/callback", gridHandler.Callback)
				r.Handle("/{gridID}/*", http.HandlerFunc(gridHandler.Proxy))
			})
			log.Infof("Grid single-login routes enabled for %d grid(s)", len(grids))
		} else {
			log.Warn("GRIDS_CONFIG_FILE contained no grids — grid routes disabled")
		}
	}

	log.Info("Serving SPA static files from /app/public")
	spa := server.SpaHandler{Dir: "/app/public"}
	router.NotFound(spa.ServeHTTP)

	srv := &http.Server{
		Handler:      router,
		Addr:         config.BridgeAddr,
		WriteTimeout: 15 * time.Minute,
		ReadTimeout:  15 * time.Second,
	}

	log.Infof("osac-proxy running at %s (upstream: %s)", config.BridgeAddr, config.FulfillmentApiUrl)
	log.Fatal(srv.ListenAndServe())
}

func newHTTPClient(tlsConfig *tls.Config) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     tlsConfig,
			IdleConnTimeout:     90 * time.Second,
			MaxIdleConnsPerHost: 2,
		},
		Timeout: 15 * time.Second,
	}
}

// newGridTLSConfig builds the TLS configuration for AI Grid hub endpoints
// from GRIDS_TLS_CA_FILE / GRIDS_TLS_INSECURE.
func newGridTLSConfig() (*tls.Config, error) {
	if config.GridsTlsInsecure {
		return &tls.Config{InsecureSkipVerify: true}, nil //nolint:gosec // opt-in dev only
	}
	if config.GridsTlsCaFile == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(config.GridsTlsCaFile)
	if err != nil {
		return nil, fmt.Errorf("read GRIDS_TLS_CA_FILE: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no certificates found in GRIDS_TLS_CA_FILE")
	}
	return &tls.Config{RootCAs: pool}, nil
}
