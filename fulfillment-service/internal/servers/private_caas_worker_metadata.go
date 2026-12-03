package servers

import (
	"context"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// clusterAPIIDAnnotation marks a BareMetalInstance as created by the osac-operator
// controller for a CaaS cluster. It is the controller's ownership claim, so a
// tenant must not be able to set or move it.
const clusterAPIIDAnnotation = "osac.openshift.io/cluster-api-id"

// guardCaaSWorkerMetadata rejects tenant writes to metadata reserved for the
// controller that creates CaaS workers. Instances without that metadata are
// ordinary instances and are left untouched.
func guardCaaSWorkerMetadata(ctx context.Context, candidate *privatev1.BareMetalInstance) error {
	if auth.IsControllerServiceAccount(ctx) {
		return nil
	}
	if candidate.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation] != "" {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"this metadata is reserved for system usage")
	}
	return nil
}

// rejectCaaSWorkerMetadataTamper keeps an update from moving CaaS worker
// ownership between instances.
func rejectCaaSWorkerMetadataTamper(
	ctx context.Context, current, candidate *privatev1.BareMetalInstance,
) error {
	if auth.IsControllerServiceAccount(ctx) {
		return nil
	}
	if current.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation] !=
		candidate.GetMetadata().GetAnnotations()[clusterAPIIDAnnotation] {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"this metadata is reserved for system usage")
	}
	return nil
}
