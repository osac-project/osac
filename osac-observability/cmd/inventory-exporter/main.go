// Command inventory-exporter publishes current OSAC ownership for COO scrapes.
package main

import (
	"context"
	"fmt"
	"github.com/osac-project/osac/osac-observability/internal/inventory"
	"k8s.io/client-go/rest"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

var families = []struct{ kind, metric, label string }{
	{"virtualmachine", "osac_vm_owner_info", "name"},
	{"persistentvolumeclaim", "osac_volume_owner_info", "persistentvolumeclaim"},
	{"hostedcluster", "osac_hosted_cluster_owner_info", "hosted_cluster"},
}
var escape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func handler(store *inventory.Store, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		last, ok := store.SyncHealth(now())
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		fmt.Fprintf(w, "synchronized=%t\nlast_refresh=%s\n", ok, last.UTC().Format(time.RFC3339Nano))
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		at := now()
		snapshot, ok := store.Snapshot(at)
		if !ok {
			return
		}
		for _, f := range families {
			for _, o := range snapshot.Ownerships() {
				if o.Key.Kind != f.kind || !o.Fresh(at.Unix()) {
					continue
				}
				fmt.Fprintf(w, `%s{workload_cluster_id="%s",namespace="%s",%s="%s",osac_tenant="%s",osac_has_project="%t"`, f.metric, escape.Replace(o.Key.ClusterID), escape.Replace(o.Key.Namespace), f.label, escape.Replace(o.Key.Name), escape.Replace(o.Tenant), o.HasProject)
				if o.HasProject {
					fmt.Fprintf(w, `,osac_project="%s"`, escape.Replace(o.Project))
				}
				if o.ResourceUID != "" {
					fmt.Fprintf(w, `,resource_uid="%s"`, escape.Replace(o.ResourceUID))
				}
				fmt.Fprintln(w, "} 1")
			}
		}
	})
	return mux
}
func main() {
	if err := run(); err != nil {
		slog.Error("Inventory exporter stopped", "error", err)
		os.Exit(1)
	}
}
func run() error {
	config, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	source, err := inventory.NewKubernetesSource(config)
	if err != nil {
		return err
	}
	store := inventory.NewStore(inventory.StoreConfig{Source: source})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.Run(ctx)
	server := http.Server{Addr: ":8080", Handler: handler(store, time.Now), ReadHeaderTimeout: 5 * time.Second}
	return server.ListenAndServe()
}
