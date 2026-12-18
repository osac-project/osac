/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/controllers"
	"github.com/osac-project/osac/fulfillment-service/internal/controllers/finalizers"
	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const workloadClusterIDLabel = "osac.openshift.io/workload-cluster-id"
const labelFeedbackRequestAnnotation = "osac.openshift.io/label-feedback-request"

const projectionTimeout = 30 * time.Second
const projectionRetryDelay = time.Second

var (
	errNoLogger     = errors.New("logger is mandatory")
	errNoConnection = errors.New("gRPC connection is mandatory")
	errNoHubCache   = errors.New("hub cache is mandatory")
)

type FunctionBuilder struct {
	logger     *slog.Logger
	connection *grpc.ClientConn
	hubCache   controllers.HubCache
}

func NewFunction() *FunctionBuilder { return &FunctionBuilder{} }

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

func (b *FunctionBuilder) Build() (controllers.ReconcilerFunction[*privatev1.WorkloadCluster], error) {
	if b.logger == nil {
		return nil, errNoLogger
	}
	if b.connection == nil {
		return nil, errNoConnection
	}
	if b.hubCache == nil {
		return nil, errNoHubCache
	}
	r := &function{
		logger:   b.logger,
		client:   privatev1.NewWorkloadClustersClient(b.connection),
		hubCache: b.hubCache,
	}
	return r.run, nil
}

type function struct {
	logger   *slog.Logger
	client   privatev1.WorkloadClustersClient
	hubCache controllers.HubCache
}

func (r *function) run(ctx context.Context, registration *privatev1.WorkloadCluster) error {
	attempt, cancel := context.WithTimeout(ctx, projectionTimeout)
	defer cancel()
	err := r.reconcile(attempt, registration)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil || controllers.IsRequeueable(err) {
		return err
	}
	if attempt.Err() == context.DeadlineExceeded || isTransientProjectionError(err) {
		return controllers.RequeueAfter(err, projectionRetryDelay)
	}
	return err
}

func (r *function) reconcile(ctx context.Context, registration *privatev1.WorkloadCluster) error {
	metadata := registration.GetMetadata()
	if !slices.Contains(metadata.GetFinalizers(), finalizers.Controller) {
		if metadata.HasDeletionTimestamp() {
			return nil
		}
		return r.updateFinalizers(ctx, registration,
			append(slices.Clone(metadata.GetFinalizers()), finalizers.Controller))
	}

	hubID := registration.GetSpec().GetSourceHub().GetId()
	if hubID == "" {
		return errors.New("WorkloadCluster has no source Hub ID")
	}
	// An entry cached before registration could still name the Hub's old namespace.
	hub, err := r.hubCache.Get(ctx, hubID)
	if err != nil {
		return controllers.RequeueAfter(fmt.Errorf("get source Hub %q: %w", hubID, err), projectionRetryDelay)
	}
	if metadata.HasDeletionTimestamp() {
		return r.delete(ctx, registration, hub)
	}
	if err := r.ensureCR(ctx, hub.Client, hub.Namespace, registration); err != nil {
		return fmt.Errorf("project WorkloadCluster %q: %w", registration.GetId(), err)
	}
	return nil
}

func isTransientProjectionError(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted:
		return true
	}
	if apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsTooManyRequests(err) ||
		apierrors.IsServiceUnavailable(err) || apierrors.IsInternalError(err) {
		return true
	}
	var networkError net.Error
	return errors.As(err, &networkError)
}

func (r *function) ensureCR(ctx context.Context, client clnt.Client, namespace string, registration *privatev1.WorkloadCluster) error {
	cr := &osacv1alpha1.WorkloadCluster{}
	key := types.NamespacedName{Name: registration.GetId(), Namespace: namespace}
	err := client.Get(ctx, key, cr)
	if apierrors.IsNotFound(err) {
		cr = &osacv1alpha1.WorkloadCluster{
			ObjectMeta: metav1.ObjectMeta{
				Name:        registration.GetId(),
				Namespace:   namespace,
				Labels:      workloadClusterLabels(registration),
				Annotations: workloadClusterAnnotations(registration),
			},
			Spec: workloadClusterSpec(registration.GetSpec(), workloadClusterProjectionName(registration)),
		}
		if err := client.Create(ctx, cr); err != nil {
			return fmt.Errorf("create WorkloadCluster CR: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("get WorkloadCluster CR: %w", err)
	} else {
		updated := cr.DeepCopy()
		updated.Labels = workloadClusterLabels(registration)
		updated.Annotations = workloadClusterAnnotations(registration)
		updated.Spec = workloadClusterSpec(registration.GetSpec(), workloadClusterProjectionName(registration))
		objectChanged := !maps.Equal(cr.Labels, updated.Labels) || !maps.Equal(cr.Annotations, updated.Annotations) ||
			!reflect.DeepEqual(cr.Spec, updated.Spec)
		if objectChanged {
			if err := client.Patch(ctx, updated, clnt.MergeFrom(cr)); err != nil {
				return fmt.Errorf("update WorkloadCluster CR: %w", err)
			}
		}
	}
	// Status is observed and written by the Hub operator, then fed back to
	// Fulfillment. Projecting the stored status here would race that writer.
	return nil
}

func workloadClusterProjectionName(registration *privatev1.WorkloadCluster) string {
	if name := registration.GetMetadata().GetName(); name != "" {
		return name
	}
	return registration.GetId()
}

func workloadClusterLabels(registration *privatev1.WorkloadCluster) map[string]string {
	result := maps.Clone(registration.GetMetadata().GetLabels())
	if result == nil {
		result = map[string]string{}
	}
	result[workloadClusterIDLabel] = registration.GetId()
	return result
}

func workloadClusterAnnotations(registration *privatev1.WorkloadCluster) map[string]string {
	result := maps.Clone(registration.GetMetadata().GetAnnotations())
	if result == nil {
		result = map[string]string{}
	}
	for key, value := range controllers.AutomaticCRAnnotations(registration.GetMetadata()) {
		result[key] = value
	}
	delete(result, labelFeedbackRequestAnnotation)
	if registration.GetSpec().HasMaasSpokeConfig() {
		for _, condition := range registration.GetStatus().GetConditions() {
			if condition.GetType() == "LabelsReconciled" && condition.GetReason() == "ObservationPending" && condition.GetStatus() == "Unknown" {
				// Wake feedback even if an edit was reverted before projection. An
				// annotation-only update preserves the CR's observed generation.
				result[labelFeedbackRequestAnnotation] = strconv.Itoa(int(registration.GetMetadata().GetVersion()))
				break
			}
		}
	}
	return result
}

func workloadClusterSpec(spec *privatev1.WorkloadClusterSpec, registrationName string) osacv1alpha1.WorkloadClusterSpec {
	result := osacv1alpha1.WorkloadClusterSpec{SourceHub: spec.GetSourceHub().GetId()}
	if spec.GetSecret() != nil {
		result.Secret = spec.GetSecret().GetId()
	}
	for _, clusterType := range spec.GetClusterTypes() {
		switch clusterType {
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_HUB:
			result.ClusterTypes = append(result.ClusterTypes, osacv1alpha1.WorkloadClusterTypeMaaSHub)
		case privatev1.ClusterType_CLUSTER_TYPE_MAAS_SPOKE:
			result.ClusterTypes = append(result.ClusterTypes, osacv1alpha1.WorkloadClusterTypeMaaSSpoke)
		case privatev1.ClusterType_CLUSTER_TYPE_VMAAS:
			result.ClusterTypes = append(result.ClusterTypes, osacv1alpha1.WorkloadClusterTypeVMaaS)
		case privatev1.ClusterType_CLUSTER_TYPE_CLAAS:
			result.ClusterTypes = append(result.ClusterTypes, osacv1alpha1.WorkloadClusterTypeCLaaS)
		}
	}
	if config := spec.GetMaasHubConfig(); config != nil {
		result.MaasHubConfig = &osacv1alpha1.MaasHubConfig{}
	}
	if config := spec.GetMaasSpokeConfig(); config != nil {
		result.MaasSpokeConfig = &osacv1alpha1.MaasSpokeConfig{
			AutoDiscovered: config.GetAutoDiscovered(),
		}
		if config.GetMaasHub() != nil {
			result.MaasSpokeConfig.MaasHub = config.GetMaasHub().GetId()
		}
		if managed := config.GetManagedCluster(); managed != nil {
			name := managed.GetName()
			if name == "" {
				// Match the operator's fallback target and the database's uniqueness key.
				name = registrationName
			}
			result.MaasSpokeConfig.ManagedCluster = &osacv1alpha1.MaasManagedClusterConfig{
				Name: name, Labels: maps.Clone(managed.GetLabels()),
				Annotations: maps.Clone(managed.GetAnnotations()),
			}
			if managed.HasHubAcceptsClient() {
				result.MaasSpokeConfig.ManagedCluster.HubAcceptsClient = ptr.To(managed.GetHubAcceptsClient())
			}
		}
	}
	return result
}

func (r *function) delete(ctx context.Context, registration *privatev1.WorkloadCluster, hub *controllers.HubEntry) error {
	cr := &osacv1alpha1.WorkloadCluster{}
	key := types.NamespacedName{Name: registration.GetId(), Namespace: hub.Namespace}
	err := hub.Client.Get(ctx, key, cr)
	if err == nil {
		if cr.DeletionTimestamp == nil {
			if err := hub.Client.Delete(ctx, cr); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete WorkloadCluster CR: %w", err)
			}
		}
		return controllers.RequeueAfterKubernetesDeletion("WorkloadCluster")
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get WorkloadCluster CR during delete: %w", err)
	}
	finalizerList := slices.DeleteFunc(slices.Clone(registration.GetMetadata().GetFinalizers()),
		func(value string) bool { return value == finalizers.Controller })
	return r.updateFinalizers(ctx, registration, finalizerList)
}

func (r *function) updateFinalizers(ctx context.Context, registration *privatev1.WorkloadCluster, values []string) error {
	updated := proto.Clone(registration).(*privatev1.WorkloadCluster)
	updated.GetMetadata().SetFinalizers(values)
	_, err := r.client.Update(ctx, privatev1.WorkloadClustersUpdateRequest_builder{
		Object: updated, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.finalizers"}},
	}.Build())
	return err
}
