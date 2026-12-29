package servers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

func TestClusterOrderHubClientUsesCancellableListWithoutDiscovery(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := osacv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const listPath = "/apis/osac.openshift.io/v1alpha1/namespaces/orders/clusterorders"
	requested := make(chan string, 1)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case requested <- req.URL.Path:
		default:
		}
		if req.URL.Path != listPath {
			http.NotFound(w, req)
			return
		}
		cancel()
		<-req.Context().Done()
	}))
	defer hub.Close()

	hubClient, err := NewClusterOrderHubClientFactory(scheme)(&rest.Config{Host: hub.URL})
	if err != nil {
		t.Fatal(err)
	}
	err = hubClient.List(ctx, &osacv1alpha1.ClusterOrderList{}, client.InNamespace("orders"), client.Limit(1))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("list returned %v, want context cancellation", err)
	}
	select {
	case path := <-requested:
		if path != listPath {
			t.Fatalf("first request was %q, want direct ClusterOrder list", path)
		}
	default:
		t.Fatal("no hub request was received")
	}
}
