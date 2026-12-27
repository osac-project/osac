package controller

import (
	"context"
	"os"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// Renew well inside the exporter's one-minute observation lease. Do not
// write status again on the immediate reconcile caused by our own update.
const identityRefresh = 20 * time.Second

func acmObservability() bool { return os.Getenv("OSAC_OBSERVABILITY_BACKEND") == "acm" }

func observationTime(id, uid, previousID, previousUID string, previous, observed int64) int64 {
	if id == "" || uid == "" {
		return 0
	}
	if id == previousID && uid == previousUID && previous <= observed && observed-previous < int64(identityRefresh/time.Second) {
		return previous
	}
	return observed
}

// A stalled informer can keep returning a deleted or reassigned workload.
// Confirm both the incarnation and the list's ownership label without the cache.
func confirmWorkload(ctx context.Context, reader client.Reader, cached, live client.Object, ownerLabel, ownerName string) bool {
	if cached.GetUID() == "" || !cached.GetDeletionTimestamp().IsZero() {
		return false
	}
	key := client.ObjectKeyFromObject(cached)
	if err := reader.Get(ctx, key, live); err != nil {
		log.FromContext(ctx).V(1).Info("Hosting workload unavailable", "workload", key, "error", err)
		return false
	}
	return live.GetUID() == cached.GetUID() && live.GetDeletionTimestamp().IsZero() && live.GetLabels()[ownerLabel] == ownerName
}

// Use the same client that observed the workload. Identity is optional for
// provisioning; on read failure the next status write withdraws attribution.
func hostingClusterID(ctx context.Context, target client.Reader) string {
	version := &unstructured.Unstructured{}
	version.SetAPIVersion("config.openshift.io/v1")
	version.SetKind("ClusterVersion")
	if err := target.Get(ctx, client.ObjectKey{Name: "version"}, version); err != nil {
		log.FromContext(ctx).V(1).Info("Hosting cluster identity unavailable", "error", err)
		return ""
	}
	id, _, _ := unstructured.NestedString(version.Object, "spec", "clusterID")
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil || parsed.String() != id {
		return ""
	}
	return id
}
