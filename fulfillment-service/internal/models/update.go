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
	"math/big"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"k8s.io/apimachinery/pkg/api/resource"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func DefaultModelResourceLimits(model *publicv1.Model) {
	if model == nil || model.GetSpec().GetMain() == nil {
		return
	}
	container := model.GetSpec().GetMain()
	container.SetLimits(DefaultMatchingModelResourceLimits(container.GetRequests(), container.GetLimits()))
}

func DefaultMatchingModelResourceLimits(requests, currentLimits map[string]string) map[string]string {
	limits := cloneStringMap(currentLimits)
	for name, value := range requests {
		if ModelResourceRequiresMatchingLimit(name) {
			if _, exists := limits[name]; !exists {
				limits[name] = value
			}
		}
	}
	return limits
}

func UpdateMatchingModelResourceLimits(
	previousRequests, previousLimits, nextRequests, nextLimits map[string]string,
) map[string]string {
	limits := cloneStringMap(nextLimits)
	for name, previousRequest := range previousRequests {
		previousLimit, hasPreviousLimit := previousLimits[name]
		if !ModelResourceRequiresMatchingLimit(name) || !hasPreviousLimit ||
			!ModelResourceQuantitiesEqual(previousLimit, previousRequest) {
			continue
		}
		if nextRequest, exists := nextRequests[name]; exists {
			limits[name] = nextRequest
		} else {
			delete(limits, name)
		}
	}
	return limits
}

func ModelResourceRequiresMatchingLimit(name string) bool {
	return strings.HasPrefix(name, "hugepages-") ||
		(strings.Contains(name, "/") && !strings.HasPrefix(name, "kubernetes.io/"))
}

func NormalizeModelUpdateMask(mask *fieldmaskpb.FieldMask) ([]string, error) {
	if mask == nil || len(mask.GetPaths()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "update_mask must contain at least one supported path")
	}
	paths := make([]string, 0, len(mask.GetPaths()))
	for _, path := range mask.GetPaths() {
		path = strings.TrimPrefix(path, "object.")
		if !supportedModelUpdatePath(path) {
			return nil, status.Errorf(codes.InvalidArgument, "update_mask path %q is not supported", path)
		}
		path = canonicalModelUpdatePath(path)
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func canonicalModelUpdatePath(path string) string {
	for _, prefix := range []string{
		"metadata.labels.", "metadata.annotations.", "spec.model.", "spec.router.",
		"spec.main.env.", "spec.main.requests.", "spec.main.limits.",
		"spec.scaling.", "spec.placement.", "spec.rollout.",
	} {
		if strings.HasPrefix(path, prefix) {
			return strings.TrimSuffix(prefix, ".")
		}
	}
	return path
}

func supportedModelUpdatePath(path string) bool {
	allowed := map[string]bool{
		"metadata.labels": true, "metadata.annotations": true,
		"spec.model": true, "spec.replicas": true, "spec.base_refs": true,
		"spec.runtime": true, "spec.router": true, "spec.main": true,
		"spec.main.image": true, "spec.main.env": true, "spec.main.requests": true,
		"spec.main.limits": true, "spec.scaling": true, "spec.placement": true,
		"spec.rollout": true,
	}
	if allowed[path] {
		return true
	}
	for _, prefix := range []string{"metadata.labels.", "metadata.annotations.", "spec.model.", "spec.router.", "spec.main.env.", "spec.main.requests.", "spec.main.limits.", "spec.scaling.", "spec.placement.", "spec.rollout."} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func ApplyModelUpdate(dst, src *publicv1.Model, paths []string) error {
	adjustMatchingLimits := !slices.Contains(paths, "spec.main") && !slices.Contains(paths, "spec.main.limits")
	for _, path := range paths {
		switch path {
		case "metadata.labels":
			dst.GetMetadata().SetLabels(cloneStringMap(src.GetMetadata().GetLabels()))
		case "metadata.annotations":
			dst.GetMetadata().SetAnnotations(cloneStringMap(src.GetMetadata().GetAnnotations()))
		case "spec.replicas":
			if src.GetSpec().HasReplicas() {
				dst.GetSpec().SetReplicas(src.GetSpec().GetReplicas())
				dst.GetSpec().SetScaling(nil)
			} else {
				dst.GetSpec().ClearReplicas()
			}
		case "spec.model":
			dst.GetSpec().SetModel(cloneModelSource(src.GetSpec().GetModel()))
		case "spec.base_refs":
			dst.GetSpec().SetBaseRefs(slices.Clone(src.GetSpec().GetBaseRefs()))
		case "spec.runtime":
			dst.GetSpec().SetRuntime(src.GetSpec().GetRuntime())
		case "spec.router":
			dst.GetSpec().SetRouter(cloneModelRouter(src.GetSpec().GetRouter()))
		case "spec.main":
			dst.GetSpec().SetMain(cloneModelContainer(src.GetSpec().GetMain()))
		case "spec.main.image":
			ensureModelMain(dst).SetImage(src.GetSpec().GetMain().GetImage())
		case "spec.main.env":
			ensureModelMain(dst).SetEnv(slices.Clone(src.GetSpec().GetMain().GetEnv()))
		case "spec.main.requests":
			container := ensureModelMain(dst)
			newRequests := src.GetSpec().GetMain().GetRequests()
			limits := container.GetLimits()
			if adjustMatchingLimits {
				limits = UpdateMatchingModelResourceLimits(container.GetRequests(), limits, newRequests, limits)
			}
			container.SetRequests(cloneStringMap(newRequests))
			container.SetLimits(limits)
		case "spec.main.limits":
			ensureModelMain(dst).SetLimits(cloneStringMap(src.GetSpec().GetMain().GetLimits()))
		case "spec.scaling":
			if src.GetSpec().GetScaling() == nil {
				dst.GetSpec().SetScaling(nil)
			} else {
				dst.GetSpec().SetScaling(proto.Clone(src.GetSpec().GetScaling()).(*publicv1.ModelScaling))
				dst.GetSpec().ClearReplicas()
			}
		case "spec.placement":
			dst.GetSpec().SetPlacement(cloneModelPlacement(src.GetSpec().GetPlacement()))
		case "spec.rollout":
			dst.GetSpec().SetRollout(cloneModelRollout(src.GetSpec().GetRollout()))
		}
	}
	return nil
}

// ParseModelResourceQuantity parses a Kubernetes quantity and normalizes an
// exact zero. The parser keeps the scale of a zero such as "0e-999999999",
// and comparing or dividing such a value computes 10^scale.
func ParseModelResourceQuantity(value string) (resource.Quantity, error) {
	quantity, err := resource.ParseQuantity(value)
	if err != nil {
		return quantity, err
	}
	if quantity.IsZero() {
		return *resource.NewQuantity(0, quantity.Format), nil
	}
	return quantity, nil
}

func ModelResourceQuantityIsIntegral(quantity resource.Quantity) bool {
	if quantity.Sign() == 0 {
		return true
	}
	decimal := quantity.AsDec()
	scale := int64(decimal.Scale())
	if scale <= 0 {
		return true
	}
	divisor := new(big.Int).Exp(big.NewInt(10), big.NewInt(scale), nil)
	remainder := new(big.Int).Rem(new(big.Int).Set(decimal.UnscaledBig()), divisor)
	return remainder.Sign() == 0
}

func ModelResourceQuantitiesEqual(left, right string) bool {
	leftQuantity, leftErr := ParseModelResourceQuantity(left)
	rightQuantity, rightErr := ParseModelResourceQuantity(right)
	return leftErr == nil && rightErr == nil && leftQuantity.Cmp(rightQuantity) == 0
}

func ensureModelMain(model *publicv1.Model) *publicv1.ModelContainer {
	if model.GetSpec().GetMain() == nil {
		model.GetSpec().SetMain(&publicv1.ModelContainer{})
	}
	return model.GetSpec().GetMain()
}

func cloneModelSource(value *publicv1.ModelSource) *publicv1.ModelSource {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelSource)
}

func cloneModelRouter(value *publicv1.ModelRouter) *publicv1.ModelRouter {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelRouter)
}

func cloneModelContainer(value *publicv1.ModelContainer) *publicv1.ModelContainer {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelContainer)
}

func cloneModelPlacement(value *publicv1.ModelPlacement) *publicv1.ModelPlacement {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelPlacement)
}

func cloneModelRollout(value *publicv1.ModelRollout) *publicv1.ModelRollout {
	if value == nil {
		return nil
	}
	return proto.Clone(value).(*publicv1.ModelRollout)
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
