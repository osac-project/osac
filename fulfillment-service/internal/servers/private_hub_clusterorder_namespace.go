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

func (s *PrivateHubsServer) requireEmptyClusterOrderNamespace(ctx context.Context, current, candidate *privatev1.HubSpec, config *rest.Config) error {
	namespace := candidate.GetNamespace()
	if namespace == "" {
		// Nothing to list; hub creation keeps its existing validation.
		return nil
	}
	if current != nil && current.GetNamespace() == namespace {
		previousHost := s.previousHubEndpoint(ctx, current)
		if previousHost != "" && strings.TrimRight(previousHost, "/") == strings.TrimRight(config.Host, "/") {
			// Rotating credentials for the same destination is not an import.
			return nil
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hub, err := s.clusterOrderHubClientFactory(config)
	if err != nil {
		s.logger.WarnContext(ctx, "Skipping the ClusterOrder namespace check: cannot create a hub client")
		return nil
	}
	var orders osacv1alpha1.ClusterOrderList
	if err := hub.List(ctx, &orders, client.InNamespace(namespace), client.Limit(1)); err != nil {
		s.logger.WarnContext(ctx, "Skipping the ClusterOrder namespace check: cannot list ClusterOrders")
		return nil
	}
	if len(orders.Items) != 0 || orders.Continue != "" {
		return status.Error(codes.FailedPrecondition, "a new or retargeted hub namespace must not contain ClusterOrders")
	}
	return nil
}

func (s *PrivateHubsServer) clusterOrderHubConfig(ctx context.Context, spec *privatev1.HubSpec) (*rest.Config, error) {
	kubeconfig, err := s.readHubKubeconfig(ctx, spec)
	if err != nil {
		return nil, err
	}
	return controllers.ParseHubRESTConfig(kubeconfig)
}

// previousHubEndpoint reads only the stored destination. It must not build a
// client config or load credentials from a legacy kubeconfig.
func (s *PrivateHubsServer) previousHubEndpoint(ctx context.Context, spec *privatev1.HubSpec) string {
	kubeconfig, err := s.readHubKubeconfig(ctx, spec)
	if err != nil {
		return ""
	}
	raw, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return ""
	}
	if selected := raw.Contexts[raw.CurrentContext]; selected != nil {
		if cluster := raw.Clusters[selected.Cluster]; cluster != nil {
			return cluster.Server
		}
	}
	return ""
}

// GetKubeconfig resolves an authorized Hub's credentials for the upgrade
// observation client, including kubeconfig Secrets stored in Vault.
func (s *PrivateHubsServer) GetKubeconfig(ctx context.Context, id string) ([]byte, string, error) {
	response, err := s.Get(ctx, privatev1.HubsGetRequest_builder{Id: id}.Build())
	if err != nil {
		return nil, "", err
	}
	spec := response.GetObject().GetSpec()
	kubeconfig, err := s.readHubKubeconfig(ctx, spec)
	return kubeconfig, spec.GetNamespace(), err
}

func (s *PrivateHubsServer) readHubKubeconfig(ctx context.Context, spec *privatev1.HubSpec) ([]byte, error) {
	kubeconfig, err := controllers.ResolveHubKubeconfig(ctx, spec, func(ctx context.Context, id string) (*privatev1.Secret, error) {
		response, err := s.secretsDao.Get().SetId(id).Do(ctx)
		if err != nil {
			return nil, err
		}
		secret := response.GetObject()
		if secret.GetBackend() == privatev1.SecretBackend_SECRET_BACKEND_VAULT && s.secretStore != nil {
			metadata := secret.GetMetadata()
			data, err := s.secretStore.Fetch(ctx, metadata.GetTenant(), metadata.GetProject(), metadata.GetName())
			if err != nil {
				return nil, err
			}
			secret.SetData(data)
		}
		return secret, nil
	})
	if err != nil {
		return nil, status.Error(codes.FailedPrecondition, "cannot resolve kubeconfig for the hub namespace check")
	}
	return kubeconfig, nil
}
