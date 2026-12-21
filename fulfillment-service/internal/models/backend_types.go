/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package models

import (
	"encoding/json"
	"slices"
	"time"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Backend Model messages use Connect JSON. These DTOs mirror the backend's
// lower-camel JSON contract so OSAC preserves all desired and observed fields.
type backendModelsListRequest struct {
	Offset *int32 `json:"offset,omitempty"`
	Limit  *int32 `json:"limit,omitempty"`
	Order  string `json:"order,omitempty"`
}
type backendModelsListResponse struct {
	Total int32          `json:"total"`
	Items []backendModel `json:"items"`
}
type backendModelResponse struct {
	Object backendModel `json:"object"`
}
type backendModelRequest struct {
	Object backendModel `json:"object"`
}
type backendModelsUpdateRequest struct {
	Object     backendModel `json:"object"`
	UpdateMask string       `json:"updateMask"`
	Lock       bool         `json:"lock"`
}
type backendModelsDeleteRequest struct {
	ID              string `json:"id"`
	ResourceVersion int32  `json:"resourceVersion"`
}
type backendModel struct {
	ID       string               `json:"id"`
	Metadata backendModelMetadata `json:"metadata"`
	Spec     backendModelSpec     `json:"spec"`
	Status   backendModelStatus   `json:"status"`
}
type backendModelMetadata struct {
	CreationTimestamp *time.Time        `json:"creationTimestamp,omitempty"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp,omitempty"`
	Creator           string            `json:"creator,omitempty"`
	Tenant            string            `json:"tenant,omitempty"`
	Name              string            `json:"name"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	Version           int32             `json:"version,omitempty"`
}
type backendModelSpec struct {
	Model     backendModelSource    `json:"model"`
	Replicas  *int32                `json:"replicas,omitempty"`
	BaseRefs  []string              `json:"baseRefs,omitempty"`
	Runtime   string                `json:"runtime,omitempty"`
	Router    *backendModelRouter   `json:"router,omitempty"`
	Main      backendModelContainer `json:"main,omitempty"`
	Scaling   *backendModelScaling  `json:"scaling,omitempty"`
	Placement backendModelPlacement `json:"placement"`
	Rollout   *backendModelRollout  `json:"rollout,omitempty"`
}
type backendModelSource struct {
	URI string `json:"uri"`
	// Name is the name the catalog serves the model as. It is the id, except
	// for catalog entries that already serve another name, which updates keep.
	// It isn't part of the API.
	Name string `json:"-"`
}
type backendModelContainer struct {
	Image    string            `json:"image,omitempty"`
	Requests map[string]string `json:"requests,omitempty"`
	Limits   map[string]string `json:"limits,omitempty"`
	Env      []backendModelEnv `json:"env,omitempty"`
}
type backendModelEnv struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type backendModelRouter struct {
	ManagedRoute bool                  `json:"managedRoute,omitempty"`
	Scheduler    bool                  `json:"scheduler,omitempty"`
	GatewayRefs  []backendModelGateway `json:"gatewayRefs,omitempty"`
}
type backendModelGateway struct {
	Name        string `json:"name"`
	Namespace   string `json:"namespace,omitempty"`
	SectionName string `json:"sectionName,omitempty"`
}
type backendModelScaling struct {
	MinReplicas int32                        `json:"minReplicas"`
	MaxReplicas int32                        `json:"maxReplicas"`
	Keda        bool                         `json:"keda"`
	Triggers    []backendModelScalingTrigger `json:"triggers,omitempty"`
}
type backendModelScalingTrigger struct {
	Type     string            `json:"type"`
	Metadata map[string]string `json:"metadata,omitempty"`
}
type backendModelPlacement struct {
	ClusterSets      []string                   `json:"clusterSets,omitempty"`
	LabelSelector    *backendModelLabelSelector `json:"labelSelector,omitempty"`
	NumberOfClusters *int32                     `json:"numberOfClusters,omitempty"`
}
type backendModelLabelSelector struct {
	MatchLabels      map[string]string                 `json:"matchLabels,omitempty"`
	MatchExpressions []backendModelSelectorRequirement `json:"matchExpressions,omitempty"`
}

// backendModelOperatorIn is the JSON name of the `In` label selector operator.
const backendModelOperatorIn = "MODEL_LABEL_SELECTOR_OPERATOR_IN"

type backendModelSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}
type backendModelRollout struct {
	Strategy string `json:"strategy,omitempty"`
}
type backendModelStatus struct {
	Phase       string                  `json:"phase,omitempty"`
	Reason      string                  `json:"reason,omitempty"`
	Message     string                  `json:"message,omitempty"`
	Placement   *backendPlacementStatus `json:"placement,omitempty"`
	Clusters    []backendModelCluster   `json:"clusters,omitempty"`
	Deployment  string                  `json:"deployment,omitempty"`
	Maas        string                  `json:"maas,omitempty"`
	Ingress     []backendModelIngress   `json:"ingress,omitempty"`
	State       string                  `json:"state,omitempty"`
	MaasMessage string                  `json:"maasMessage,omitempty"`
}
type backendPlacementStatus struct {
	NumberOfSelectedClusters int32    `json:"numberOfSelectedClusters,omitempty"`
	SelectedClusters         []string `json:"selectedClusters,omitempty"`
}
type backendModelCluster struct {
	Cluster           string `json:"cluster"`
	Phase             string `json:"phase,omitempty"`
	Reason            string `json:"reason,omitempty"`
	Message           string `json:"message,omitempty"`
	Deployment        string `json:"deployment,omitempty"`
	DeploymentMessage string `json:"deploymentMessage,omitempty"`
	Sync              string `json:"sync,omitempty"`
	SyncMessage       string `json:"syncMessage,omitempty"`
	State             string `json:"state,omitempty"`
	ViewURL           string `json:"viewUrl,omitempty"`
	ViewTarget        string `json:"viewTarget,omitempty"`
}
type backendModelIngress struct {
	Cluster string `json:"cluster"`
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

func backendModelFromOSAC(model *publicv1.Model) (backendModel, error) {
	data, err := protojson.Marshal(model)
	if err != nil {
		return backendModel{}, err
	}
	var result backendModel
	if err := json.Unmarshal(data, &result); err != nil {
		return backendModel{}, err
	}
	// Desired-state writes never accept caller-supplied observations.
	result.Status = backendModelStatus{}
	return result, nil
}

func backendModelForUpdate(model *publicv1.Model, current backendModel) (backendModel, error) {
	result, err := backendModelFromOSAC(model)
	if err != nil {
		return backendModel{}, err
	}
	result.Metadata.Version = current.Metadata.Version
	result.Spec.Model.Name = current.Spec.Model.Name
	if result.Spec.Router == nil && current.Spec.Router != nil {
		router := *current.Spec.Router
		router.GatewayRefs = slices.Clone(current.Spec.Router.GatewayRefs)
		result.Spec.Router = &router
	}
	return result, nil
}

func (m backendModel) toOSAC() (*publicv1.Model, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	result := &publicv1.Model{}
	if err := (protojson.UnmarshalOptions{}).Unmarshal(data, result); err != nil {
		return nil, err
	}
	return result, nil
}

func backendModelSelectedClusters(model backendModel) []string {
	var clusters []string
	if model.Status.Placement != nil && len(model.Status.Placement.SelectedClusters) > 0 {
		clusters = slices.Clone(model.Status.Placement.SelectedClusters)
	} else if model.Spec.Placement.LabelSelector != nil {
		if name := model.Spec.Placement.LabelSelector.MatchLabels["name"]; name != "" {
			clusters = append(clusters, name)
		}
		for _, expression := range model.Spec.Placement.LabelSelector.MatchExpressions {
			if expression.Key == "name" && expression.Operator == backendModelOperatorIn {
				clusters = append(clusters, expression.Values...)
			}
		}
	}
	slices.Sort(clusters)
	return slices.Compact(clusters)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func copyProtoMessage(source, destination proto.Message) error {
	data, err := protojson.Marshal(source)
	if err != nil {
		return err
	}
	return (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, destination)
}
