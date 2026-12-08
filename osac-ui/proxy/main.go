package main

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac/proxy/auth"
	"github.com/osac/proxy/bridge"
	"github.com/osac/proxy/config"
	aigridconfig "github.com/osac/proxy/internal/aigrid/config"
	proxylog "github.com/osac/proxy/log"
	proxymiddleware "github.com/osac/proxy/middleware"
	"github.com/osac/proxy/server"
)

func main() {
	plugins, err := loadPluginConfig(config.PluginsConfig)
	if err != nil {
		log.Fatal(err)
	}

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
	if err := registerAIGridRoutes(router, config.AIGridRelayURL, config.AIGridRelayCAFile, func(r *http.Request, err error) {
		log.WithError(err).WithField("path", r.URL.Path).Warn("AI Grid relay request failed")
	}); err != nil {
		log.WithError(err).Fatal("Failed to configure native AI Grid")
	}
	registerPluginSourceRoutes(router, plugins)
	for _, plugin := range plugins {
		if plugin.Backend == nil {
			continue
		}
		backendPath := pluginBackendPath(plugin.ID)
		handler := pluginBackendHandler(plugin, tlsConfig, func(r *http.Request, err error) {
			log.WithError(err).WithField("path", r.URL.Path).Warn("plugin backend request failed")
		})
		router.Handle(backendPath, handler)
		router.Handle(backendPath+"/*", handler)
	}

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
		consoleWSHandler, err := bridge.NewConsoleWebSocketProxy(config.FulfillmentApiUrl, tlsConfig.Clone())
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

		connectHandler, err := bridge.NewConnectJSONProxy(grpcTarget, tlsConfig.Clone(), reflectionToken)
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

	log.Info("Serving SPA static files from /app/public")
	spa := server.SpaHandler{Dir: "/app/public", ContentSecurityPolicy: pluginCSP(plugins)}
	if config.AIGridRelayURL != "" {
		origin, err := aigridconfig.MapTileSource(config.AIGridMapTileURL)
		if err != nil {
			log.WithError(err).Fatal("Failed to configure AI Grid map tiles")
		}
		spa.ContentSecurityPolicy += "; img-src 'self' data: blob:"
		if origin != "" {
			spa.ContentSecurityPolicy += " " + origin
		}
		spa.StyleNonce = true
	}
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
			TLSClientConfig:     tlsConfig.Clone(),
			IdleConnTimeout:     90 * time.Second,
			MaxIdleConnsPerHost: 2,
		},
		Timeout: 15 * time.Second,
	}
}

func registerPluginSourceRoutes(router chi.Router, plugins []pluginDefinition) {
	handler := pluginSourcesHandler(plugins).ServeHTTP
	router.Get("/api/plugins", handler)
}

func newProxyTransport(tlsConfig *tls.Config) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if tlsConfig != nil {
		// Avoid the shared-TLS ALPN issue from OSAC-3081: DefaultTransport attempts
		// HTTP/2 and mutates NextProtos during setup, so keep it off shared config.
		transport.TLSClientConfig = tlsConfig.Clone()
	}
	transport.IdleConnTimeout = 90 * time.Second
	transport.ResponseHeaderTimeout = 30 * time.Second
	return transport
}

func pluginBackendHandler(plugin pluginDefinition, tlsConfig *tls.Config, onError func(*http.Request, error)) http.Handler {
	if plugin.Backend == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "plugin service unavailable", http.StatusBadGateway)
		})
	}

	target, err := url.Parse(plugin.Backend.URL)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "plugin service unavailable", http.StatusBadGateway)
		})
	}

	backendPath := pluginBackendPath(plugin.ID)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
		},
		Transport: newProxyTransport(tlsConfig),
		ModifyResponse: func(response *http.Response) error {
			response.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if onError != nil {
				onError(r, err)
			}
			http.Error(w, "plugin service unavailable", http.StatusBadGateway)
		},
	}
	return proxymiddleware.PluginBackendAuth(http.StripPrefix(backendPath, proxy))
}
