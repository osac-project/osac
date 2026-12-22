// Command metrics-stamper runs the management-cluster write-path proxy. It
// sits between the platform Prometheus and Thanos Receive, watches the OSAC
// inventory resources, and stamps osac_tenant and osac_project labels on
// series the inventory attributes to a tenant: VM series by name or launcher
// namespace, volume series by PVC name, and cluster series by cluster name.
// Series with no attribution are forwarded unchanged.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/osac-project/osac/osac-observability/internal/inventory"
	"github.com/osac-project/osac/osac-observability/internal/stamper"
	"k8s.io/client-go/rest"
)

func main() {
	upstream, err := url.Parse(valueOr("STAMPER_UPSTREAM", "https://thanos-receive.osac-observability.svc.cluster.local:19291/api/v1/receive"))
	if err != nil {
		slog.Error("parsing upstream URL", "error", err)
		os.Exit(1)
	}
	listen := valueOr("STAMPER_LISTEN", ":19291")

	restConfig, err := rest.InClusterConfig()
	if err != nil {
		slog.Error("in-cluster configuration", "error", err)
		os.Exit(1)
	}
	source, err := inventory.NewKubernetesSource(restConfig)
	if err != nil {
		slog.Error("building inventory source", "error", err)
		os.Exit(1)
	}
	store := inventory.NewStore(inventory.StoreConfig{Source: source})

	handler, err := stamper.NewHandler(stamper.HandlerConfig{
		Upstream: upstream,
		Snapshot: store,
		Client:   upstreamClient(),
	})
	if err != nil {
		slog.Error("building handler", "error", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go store.Run(ctx)

	probe := http.NewServeMux()
	probe.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	probe.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if snapshot, ok := store.Snapshot(time.Now()); !ok || snapshot == nil {
			http.Error(w, "inventory not synchronized", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	go func() {
		if err := http.ListenAndServe(valueOr("STAMPER_PROBE_LISTEN", ":19292"), probe); err != nil {
			slog.Error("probe listener", "error", err)
			os.Exit(1)
		}
	}()

	slog.Info("listening", "address", listen, "upstream", upstream.String())
	// Prometheus's remote-write entry keeps its TLS config pointed at the
	// service CA, so the stamper serves the same kind of certificate Receive
	// did: a service-serving cert signed for the stamper's Service name. A
	// missing certificate is fatal rather than degraded to plain HTTP, which
	// would make every Prometheus write fail on the TLS handshake.
	certFile := valueOr("STAMPER_TLS_CERT", "/etc/stamper/tls/tls.crt")
	keyFile := valueOr("STAMPER_TLS_KEY", "/etc/stamper/tls/tls.key")
	if err := http.ListenAndServeTLS(listen, certFile, keyFile, handler); err != nil {
		slog.Error("serving", "error", err)
		os.Exit(1)
	}
}

func valueOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// upstreamClient trusts the service CA bundle that signs Thanos Receive's
// remote-write certificate. The ConfigMap is kept current by the remote-write
// hook; an unreadable or empty bundle is fatal, because forwarding writes
// unverified would let any in-cluster endpoint impersonate Receive.
func upstreamClient() *http.Client {
	caPath := valueOr("STAMPER_CA_BUNDLE", "/etc/stamper/receive-ca/service-ca.crt")
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		slog.Error("reading CA bundle", "path", caPath, "error", err)
		os.Exit(1)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		slog.Error("parsing CA bundle", "path", caPath)
		os.Exit(1)
	}
	return &http.Client{
		Timeout:   time.Minute,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
}
