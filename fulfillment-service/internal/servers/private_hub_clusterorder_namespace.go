package servers

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// NewClusterOrderHubClientFactory maps the known resource without discovery.
// The namespace check's List context then bounds its only network request.
func NewClusterOrderHubClientFactory(scheme *runtime.Scheme) HubClientFactory {
	gv := osacv1alpha1.GroupVersion
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{gv})
	mapper.AddSpecific(gv.WithKind("ClusterOrder"), gv.WithResource("clusterorders"),
		gv.WithResource("clusterorder"), meta.RESTScopeNamespace)
	return func(config *rest.Config) (client.Client, error) {
		return client.New(config, client.Options{Scheme: scheme, Mapper: mapper})
	}
}

func (s *PrivateHubsServer) requireEmptyClusterOrderNamespace(ctx context.Context, current, candidate *privatev1.HubSpec) error {
	namespace := candidate.GetNamespace()
	if namespace == "" {
		// Nothing to list; hub creation keeps its existing validation.
		return nil
	}
	config, err := s.clusterOrderHubConfig(ctx, candidate)
	if err != nil {
		// A hub whose kubeconfig cannot be resolved or parsed here keeps
		// the pre-existing acceptance behavior. The check below only binds
		// hubs Fulfillment can actually read.
		s.logger.WarnContext(ctx, "Skipping the ClusterOrder namespace check: cannot build a hub client",
			"error", err.Error())
		return nil
	}
	if current != nil && current.GetNamespace() == namespace {
		previous, err := s.clusterOrderHubConfig(ctx, current)
		if err == nil && strings.TrimRight(previous.Host, "/") == strings.TrimRight(config.Host, "/") {
			// Rotating credentials for the same destination is not an import.
			return nil
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hub, err := s.clusterOrderHubClientFactory(config)
	if err != nil {
		s.logger.WarnContext(ctx, "Skipping the ClusterOrder namespace check: cannot create a hub client",
			"error", err.Error())
		return nil
	}
	var orders osacv1alpha1.ClusterOrderList
	if err := hub.List(ctx, &orders, client.InNamespace(namespace), client.Limit(1)); err != nil {
		s.logger.WarnContext(ctx, "Skipping the ClusterOrder namespace check: cannot list ClusterOrders",
			"error", err.Error())
		return nil
	}
	if len(orders.Items) != 0 || orders.Continue != "" {
		return status.Error(codes.FailedPrecondition, "a new or retargeted hub namespace must not contain ClusterOrders")
	}
	return nil
}

func (s *PrivateHubsServer) clusterOrderHubConfig(ctx context.Context, spec *privatev1.HubSpec) (*rest.Config, error) {
	kubeconfig, err := controllers.ResolveHubKubeconfig(ctx, spec, func(ctx context.Context, id string) (*privatev1.Secret, error) {
		response, err := s.secretsDao.Get().SetId(id).Do(ctx)
		if err != nil {
			return nil, err
		}
		return response.GetObject(), nil
	})
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "cannot resolve kubeconfig for the hub namespace check")
	}
	return parseClusterOrderHubConfig(kubeconfig)
}

func parseClusterOrderHubConfig(kubeconfig []byte) (*rest.Config, error) {
	raw, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid hub kubeconfig")
	}
	selected := raw.Contexts[raw.CurrentContext]
	if selected == nil {
		return nil, status.Error(codes.InvalidArgument, "hub kubeconfig has no current context")
	}
	// The API server must not execute credential helpers or read local files
	// referenced by a submitted hub kubeconfig. Check before ClientConfig,
	// which can read a token file while constructing the REST config.
	user := raw.AuthInfos[selected.AuthInfo]
	cluster := raw.Clusters[selected.Cluster]
	if (user != nil && (user.Exec != nil || user.AuthProvider != nil || user.TokenFile != "" ||
		user.ClientCertificate != "" || user.ClientKey != "")) || (cluster != nil && cluster.CertificateAuthority != "") {
		return nil, status.Error(codes.InvalidArgument, "hub kubeconfig must use embedded credentials without credential helpers or local files")
	}
	config, err := clientcmd.NewDefaultClientConfig(*raw, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid hub kubeconfig")
	}
	return config, nil
}
