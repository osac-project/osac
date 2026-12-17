/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package onboarding reconciles Tenant objects into Tenant CRDs on all hub clusters.
package onboarding

//go:generate mockgen -destination=tenants_client_mock.go -package=onboarding github.com/osac-project/osac/proto/gen/osac/private/v1 TenantsClient
//go:generate mockgen -destination=projects_client_mock.go -package=onboarding github.com/osac-project/osac/proto/gen/osac/private/v1 ProjectsClient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	"github.com/osac-project/osac/fulfillment-service/internal/kubernetes/labels"
	"github.com/osac-project/osac/fulfillment-service/internal/masks"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const tenantDeletionRetryInterval = time.Second

// tenantDeletingAnnotation records on the hub Tenant CR that the fulfillment Tenant has been asked to delete. It is
// set as soon as deletion is accepted so operators see the intent while projects are still being archived; the CR
// itself is only removed after every project is gone, so the annotation never triggers workload or storage teardown.
const tenantDeletingAnnotation = "osac.openshift.io/tenant-deleting"

// tenantDeletingAnnotationTimeout bounds the best-effort annotation, so a hub that doesn't answer cannot hold the
// teardown requeue that also reconciles other tenants. It is a variable only so tests can shorten it.
var tenantDeletingAnnotationTimeout = 15 * time.Second

type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	hubCache   controllers.HubCache
}

type function struct {
	logger         *slog.Logger
	hubCache       controllers.HubCache
	tenantsClient  privatev1.TenantsClient
	projectsClient privatev1.ProjectsClient
	hubsClient     privatev1.HubsClient
	maskCalculator *masks.Calculator
}

type task struct {
	r      *function
	tenant *privatev1.Tenant
}

func NewFunction() *FunctionBuilder {
	return &FunctionBuilder{}
}

func (b *FunctionBuilder) SetLogger(value *slog.Logger) *FunctionBuilder {
	b.logger = value
	return b
}

func (b *FunctionBuilder) SetConnection(value *grpc.ClientConn) *FunctionBuilder {
	b.connection = value
	return b
}

func (b *FunctionBuilder) SetHubCache(value controllers.HubCache) *FunctionBuilder {
	b.hubCache = value
	return b
}

func (b *FunctionBuilder) Build() (result controllers.ReconcilerFunction[*privatev1.Tenant], err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.connection == nil {
		err = errors.New("connection is mandatory")
		return
	}
	if b.hubCache == nil {
		err = errors.New("hub cache is mandatory")
		return
	}

	object := &function{
		logger:         b.logger,
		tenantsClient:  privatev1.NewTenantsClient(b.connection),
		projectsClient: privatev1.NewProjectsClient(b.connection),
		hubsClient:     privatev1.NewHubsClient(b.connection),
		hubCache:       b.hubCache,
		maskCalculator: masks.NewCalculator().Build(),
	}
	result = object.run
	return
}

func (r *function) run(ctx context.Context, tenant *privatev1.Tenant) error {
	oldTenant := proto.Clone(tenant).(*privatev1.Tenant)
	t := task{
		r:      r,
		tenant: tenant,
	}
	var err error
	if t.addFinalizer() {
		// Persist both barriers before doing any external work.
	} else if tenant.HasMetadata() && tenant.GetMetadata().HasDeletionTimestamp() {
		err = t.delete(ctx)
	} else {
		err = t.update(ctx)
	}
	updateMask := r.maskCalculator.Calculate(oldTenant, tenant)
	if len(updateMask.GetPaths()) > 0 {
		_, updateErr := r.tenantsClient.Update(ctx, privatev1.TenantsUpdateRequest_builder{
			Object:     tenant,
			UpdateMask: updateMask,
			Lock:       true,
		}.Build())
		// Return the write error too, so the reconciler loop can retry a conflict.
		if updateErr != nil {
			if err == nil {
				err = updateErr
			} else {
				err = errors.Join(err, updateErr)
			}
		}
	}
	return err
}

func (t *task) update(ctx context.Context) error {
	hubs, err := t.listAllHubs(ctx)
	if err != nil {
		return err
	}

	for _, hub := range hubs {
		hubEntry, err := t.r.hubCache.Get(ctx, hub.GetId())
		if err != nil {
			if errors.Is(err, controllers.ErrHubNotFound) {
				t.r.logger.DebugContext(ctx, "Hub not found, skipping",
					slog.String("hub_id", hub.GetId()),
				)
				continue
			}
			return fmt.Errorf("failed to get hub %s: %w", hub.GetId(), err)
		}

		if err := t.createOrUpdateOnHub(ctx, hub.GetId(), hubEntry); err != nil {
			t.r.logger.ErrorContext(ctx, "Failed to sync tenant to hub",
				slog.String("hub_id", hub.GetId()),
				slog.String("tenant_id", t.tenant.GetId()),
				slog.String("error", err.Error()),
			)
			t.setFailed(fmt.Sprintf(
				"Failed to sync tenant to hub '%s'", hub.GetId(),
			))
			return err
		}
	}

	t.clearFailed()
	return nil
}

func (t *task) clearFailed() {
	if !t.tenant.HasStatus() {
		return
	}
	if t.tenant.GetStatus().GetState() == privatev1.TenantState_TENANT_STATE_FAILED {
		if t.tenant.GetStatus().GetIdpTenantName() != "" {
			t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_SYNCED)
		} else {
			t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_PENDING)
		}
		t.tenant.GetStatus().ClearMessage()
	}
}

func (t *task) createOrUpdateOnHub(ctx context.Context, hubId string, hubEntry *controllers.HubEntry) error {
	tenantName := t.tenant.GetMetadata().GetName()
	object := &osacv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: hubEntry.Namespace,
			Name:      tenantName,
		},
	}
	result, err := controllerutil.CreateOrPatch(ctx, hubEntry.Client, object, func() error {
		if object.Labels == nil {
			object.Labels = make(map[string]string)
		}
		object.Labels[labels.TenantUuid] = tenantName
		object.Labels[labels.TenantID] = t.tenant.GetId()
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to create or patch tenant on hub %s: %w", hubId, err)
	}
	t.r.logger.DebugContext(ctx, fmt.Sprintf("%s tenant", result),
		slog.String("hub_id", hubId),
		slog.String("namespace", object.GetNamespace()),
		slog.String("name", object.GetName()),
	)

	if err := t.ensureNamespaceOnHub(ctx, hubId, hubEntry); err != nil {
		return err
	}

	return nil
}

func (t *task) ensureNamespaceOnHub(ctx context.Context, hubId string, hubEntry *controllers.HubEntry) error {
	tenantName := t.tenant.GetMetadata().GetName()
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: tenantName,
		},
	}
	result, err := controllerutil.CreateOrPatch(ctx, hubEntry.Client, ns, func() error {
		if ns.Labels == nil {
			ns.Labels = make(map[string]string)
		}
		ns.Labels[labels.TenantRef] = tenantName
		ns.Labels[labels.Project] = hubEntry.Namespace
		return nil
	})
	if err != nil {
		return fmt.Errorf("failed to create or patch namespace on hub %s: %w", hubId, err)
	}
	t.r.logger.DebugContext(ctx, fmt.Sprintf("%s tenant namespace", result),
		slog.String("hub_id", hubId),
		slog.String("name", tenantName),
	)
	return nil
}

func (t *task) delete(ctx context.Context) error {
	if !slices.Contains(t.tenant.GetMetadata().GetFinalizers(), finalizers.TenantOnboarding) {
		return nil
	}

	// Wait for all projects (including projects whose deletion is still in
	// progress) to be archived before deleting the Tenant CR or Namespace on
	// any hub, so project workloads and volumes finish deprovisioning before
	// hub storage teardown begins.
	listFilter := fmt.Sprintf(
		"this.metadata.tenant == %q",
		t.tenant.GetMetadata().GetName(),
	)
	listResp, err := t.r.projectsClient.List(ctx, privatev1.ProjectsListRequest_builder{
		Filter: new(listFilter),
		Limit:  new(int32(0)),
	}.Build())
	if err != nil {
		return controllers.RequeueAfter(
			fmt.Errorf("failed to query for remaining projects: %w", err),
			tenantDeletionRetryInterval,
		)
	}
	if listResp.GetTotal() > 0 {
		t.markTenantsDeleting(ctx)
		return controllers.RequeueAfter(
			fmt.Errorf("tenant still has %d project(s) pending deletion", listResp.GetTotal()),
			tenantDeletionRetryInterval,
		)
	}

	hubs, err := t.listAllHubs(ctx)
	if err != nil {
		return err
	}

	crStillPresent := false
	for _, hub := range hubs {
		hubEntry, err := t.r.hubCache.Get(ctx, hub.GetId())
		if err != nil {
			if errors.Is(err, controllers.ErrHubNotFound) {
				controllers.RemoveFinalizerOnDecommissionedHub(
					ctx, t.r.logger, hub.GetId(),
					"tenant_id", t.tenant.GetId(), t.removeFinalizer,
				)
				continue
			}
			return fmt.Errorf("failed to get hub %s: %w", hub.GetId(), err)
		}

		existing, err := t.getKubeObject(ctx, hubEntry)
		if err != nil {
			return err
		}
		if existing == nil {
			continue
		}

		if existing.GetDeletionTimestamp() == nil {
			err = hubEntry.Client.Delete(ctx, existing)
			if err != nil {
				return fmt.Errorf("failed to delete tenant on hub %s: %w", hub.GetId(), err)
			}
			t.r.logger.DebugContext(ctx, "Deleted tenant",
				slog.String("hub_id", hub.GetId()),
				slog.String("namespace", existing.GetNamespace()),
				slog.String("name", existing.GetName()),
			)
		} else {
			t.r.logger.DebugContext(ctx, "Tenant is still being deleted, waiting for K8s finalizers",
				slog.String("hub_id", hub.GetId()),
				slog.String("namespace", existing.GetNamespace()),
				slog.String("name", existing.GetName()),
			)
		}

		if err := t.deleteNamespaceOnHub(ctx, hub.GetId(), hubEntry); err != nil {
			return err
		}
		crStillPresent = true
	}
	if crStillPresent {
		return controllers.RequeueAtInterval(
			fmt.Errorf("tenant CR still present on one or more hubs"),
			tenantDeletionRetryInterval,
		)
	}

	t.removeFinalizer()
	return nil
}

// markTenantsDeleting records the deletion intent on the hub Tenant CRs. It is best effort: a failure to annotate
// must not delay project archival or the removal of the CR and namespace that follows it.
func (t *task) markTenantsDeleting(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, tenantDeletingAnnotationTimeout)
	defer cancel()
	hubs, err := t.listAllHubs(ctx)
	if err != nil {
		t.r.logger.WarnContext(ctx, "Failed to list hubs to record tenant deletion", slog.Any("error", err))
		return
	}
	for _, hub := range hubs {
		hubEntry, err := t.r.hubCache.Get(ctx, hub.GetId())
		if err != nil {
			if !errors.Is(err, controllers.ErrHubNotFound) {
				t.r.logger.WarnContext(ctx, "Failed to get hub to record tenant deletion",
					slog.String("hub_id", hub.GetId()), slog.Any("error", err))
			}
			continue
		}
		existing, err := t.getKubeObject(ctx, hubEntry)
		if err != nil {
			t.r.logger.WarnContext(ctx, "Failed to get tenant to record its deletion",
				slog.String("hub_id", hub.GetId()), slog.Any("error", err))
			continue
		}
		if existing == nil || existing.GetDeletionTimestamp() != nil {
			continue
		}
		if existing.GetAnnotations()[tenantDeletingAnnotation] == "true" {
			continue
		}
		patch := clnt.MergeFrom(existing.DeepCopy())
		annotations := existing.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[tenantDeletingAnnotation] = "true"
		existing.SetAnnotations(annotations)
		if err := hubEntry.Client.Patch(ctx, existing, patch); err != nil {
			t.r.logger.WarnContext(ctx, "Failed to record tenant deletion on hub",
				slog.String("hub_id", hub.GetId()), slog.Any("error", err))
		}
	}
}

func (t *task) deleteNamespaceOnHub(ctx context.Context, hubId string, hubEntry *controllers.HubEntry) error {
	tenantName := t.tenant.GetMetadata().GetName()
	ns := &corev1.Namespace{}
	err := hubEntry.Client.Get(ctx, clnt.ObjectKey{Name: tenantName}, ns)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to get namespace on hub %s: %w", hubId, err)
	}
	if ns.GetDeletionTimestamp() != nil {
		t.r.logger.DebugContext(ctx, "Tenant namespace is already being deleted",
			slog.String("hub_id", hubId),
			slog.String("name", tenantName),
		)
		return nil
	}
	err = hubEntry.Client.Delete(ctx, ns)
	if err != nil {
		return fmt.Errorf("failed to delete namespace on hub %s: %w", hubId, err)
	}
	t.r.logger.DebugContext(ctx, "Deleted tenant namespace",
		slog.String("hub_id", hubId),
		slog.String("name", tenantName),
	)
	return nil
}

func (t *task) getKubeObject(ctx context.Context, hubEntry *controllers.HubEntry) (result *osacv1alpha1.Tenant, err error) {
	tenantName := t.tenant.GetMetadata().GetName()
	object := &osacv1alpha1.Tenant{}
	err = hubEntry.Client.Get(ctx, clnt.ObjectKey{
		Namespace: hubEntry.Namespace,
		Name:      tenantName,
	}, object)
	if err != nil {
		if apierrors.IsNotFound(err) {
			err = nil
			return
		}
		return
	}
	result = object
	return
}

func (t *task) listAllHubs(ctx context.Context) ([]*privatev1.Hub, error) {
	hubs, err := controllers.ListAllHubs(ctx, t.r.hubsClient)
	if err != nil {
		return nil, fmt.Errorf("failed to list hubs: %w", err)
	}
	return hubs, nil
}

func (t *task) addFinalizer() bool {
	return finalizers.PrepareTenant(t.tenant)
}

func (t *task) removeFinalizer() {
	if !t.tenant.HasMetadata() {
		return
	}
	list := t.tenant.GetMetadata().GetFinalizers()
	if slices.Contains(list, finalizers.TenantOnboarding) {
		list = slices.DeleteFunc(list, func(item string) bool {
			return item == finalizers.TenantOnboarding
		})
		t.tenant.GetMetadata().SetFinalizers(list)
	}
}

func (t *task) setFailed(message string) {
	if !t.tenant.HasStatus() {
		t.tenant.SetStatus(&privatev1.TenantStatus{})
	}
	t.tenant.GetStatus().SetState(privatev1.TenantState_TENANT_STATE_FAILED)
	t.tenant.GetStatus().SetMessage(message)
}
