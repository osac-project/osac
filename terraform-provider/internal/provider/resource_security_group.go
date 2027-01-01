//
// Copyright (c) 2026 Red Hat, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
// an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
// specific language governing permissions and limitations under the License.
//

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	gen "github.com/osac-project/osac/terraform-provider/internal/gen/resource_security_group"
)

// Ensure the resource satisfies the interfaces:
var (
	_ resource.Resource                = &securityGroupResource{}
	_ resource.ResourceWithImportState = &securityGroupResource{}
)

// securityGroupResource manages SecurityGroup resources. The schema and the models are generated from the API
// definitions; this file contains only the CRUD glue: the tenant placement, the update mask handling and the wait
// for the firewall backend to apply the rules.
type securityGroupResource struct {
	client *Client
}

// NewSecurityGroupResource creates a new resource.
func NewSecurityGroupResource() resource.Resource {
	return &securityGroupResource{}
}

// Metadata is the implementation of the resource.Resource interface.
func (r *securityGroupResource) Metadata(ctx context.Context,
	request resource.MetadataRequest, response *resource.MetadataResponse) {
	response.TypeName = request.ProviderTypeName + "_security_group"
}

// Schema is the implementation of the resource.Resource interface. The schema is the one generated from the API
// definitions; the status is exempt from the state-for-unknown modifier because every apply recomputes it.
func (r *securityGroupResource) Schema(ctx context.Context,
	request resource.SchemaRequest, response *resource.SchemaResponse) {
	response.Schema = useStateForUnknown(gen.SecurityGroupResourceSchema(ctx), "status")
}

// Configure is the implementation of the resource.Resource interface.
func (r *securityGroupResource) Configure(ctx context.Context,
	request resource.ConfigureRequest, response *resource.ConfigureResponse) {
	if request.ProviderData == nil {
		return
	}
	r.client = clientFromResource(ctx, request, response)
}

// Create is the implementation of the resource.Resource interface.
func (r *securityGroupResource) Create(ctx context.Context,
	request resource.CreateRequest, response *resource.CreateResponse) {
	var plan gen.SecurityGroupModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	if response.Diagnostics.HasError() {
		return
	}

	body, err := r.buildBody(ctx, plan)
	if err != nil {
		response.Diagnostics.AddError("Failed to prepare the security group", err.Error())
		return
	}
	data, err := r.client.create(ctx, securityGroupsPath, body)
	if err != nil {
		response.Diagnostics.AddError(
			"Failed to create security group",
			fmt.Sprintf("Failed to create the security group '%s': %s",
				plan.Metadata.Name.ValueString(), err),
		)
		return
	}
	var created struct {
		Id string `json:"id"`
	}
	_ = json.Unmarshal(data, &created)

	// The firewall backend applies the rules asynchronously; wait until it has, so a security group is only
	// reported created once instances can be attached to it:
	data, err = r.waitForReady(ctx, created.Id)
	if err != nil {
		response.Diagnostics.AddError(
			"Failed to create security group",
			fmt.Sprintf(
				"The security group '%s' was created, but its rules aren't ready: %s. The security group may "+
					"still exist; run 'tofu destroy' to remove it.",
				plan.Metadata.Name.ValueString(), err,
			),
		)
		return
	}

	plan.Id = types.StringValue(created.Id)
	r.refresh(ctx, &plan, data)
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

// Read is the implementation of the resource.Resource interface.
func (r *securityGroupResource) Read(ctx context.Context,
	request resource.ReadRequest, response *resource.ReadResponse) {
	var state gen.SecurityGroupModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	data, err := r.client.get(ctx, securityGroupsPath, state.Id.ValueString())
	if err != nil {
		if isNotFound(err) {
			response.State.RemoveResource(ctx)
			return
		}
		response.Diagnostics.AddError(
			"Failed to read security group",
			fmt.Sprintf("Failed to read the security group '%s': %s", state.Id.ValueString(), err),
		)
		return
	}
	r.refresh(ctx, &state, data)
	response.Diagnostics.Append(response.State.Set(ctx, &state)...)
}

// Update is the implementation of the resource.Resource interface. The ingress and egress rule lists are replaced
// as a whole, which is what the API requires; everything else forces a replacement.
func (r *securityGroupResource) Update(ctx context.Context,
	request resource.UpdateRequest, response *resource.UpdateResponse) {
	var plan gen.SecurityGroupModel
	response.Diagnostics.Append(request.Plan.Get(ctx, &plan)...)
	if response.Diagnostics.HasError() {
		return
	}
	var state gen.SecurityGroupModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}

	body, err := r.buildBody(ctx, plan)
	if err != nil {
		response.Diagnostics.AddError("Failed to prepare the security group", err.Error())
		return
	}
	// The virtual network is immutable, and the rule lists are always sent whole. They are only sent when they
	// actually changed: the status is refreshed from the server and drifts on its own (its message reflects the
	// backend applying rules), and sending updates for those phantom differences races with the backend, which
	// rejects updates while it isn't READY.
	spec, _ := body["spec"].(map[string]any)
	delete(spec, "virtual_network")
	body["id"] = state.Id.ValueString()
	mask := []string{}
	if !plan.Spec.Ingress.Equal(state.Spec.Ingress) || !plan.Spec.Egress.Equal(state.Spec.Egress) {
		mask = append(mask, "spec.ingress", "spec.egress")
	}
	if metadata, ok := body["metadata"].(map[string]any); ok {
		if _, ok := metadata["labels"]; ok {
			mask = append(mask, "metadata.labels")
		}
	}
	if len(mask) == 0 {
		plan.Id = types.StringValue(state.Id.ValueString())
		plan.Status = state.Status
		if value, ok := settle(ctx, plan.Spec).(gen.SpecValue); ok {
			plan.Spec = value
		}
		if value, ok := settle(ctx, plan.Metadata).(gen.MetadataValue); ok {
			plan.Metadata = value
		}
		response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
		return
	}
	data, err := r.client.update(ctx, securityGroupsPath, state.Id.ValueString(), body, mask)
	if err != nil {
		response.Diagnostics.AddError(
			"Failed to update security group",
			fmt.Sprintf("Failed to update the security group '%s': %s", state.Id.ValueString(), err),
		)
		return
	}

	plan.Id = types.StringValue(state.Id.ValueString())
	r.refresh(ctx, &plan, data)
	response.Diagnostics.Append(response.State.Set(ctx, &plan)...)
}

// Delete is the implementation of the resource.Resource interface.
func (r *securityGroupResource) Delete(ctx context.Context,
	request resource.DeleteRequest, response *resource.DeleteResponse) {
	var state gen.SecurityGroupModel
	response.Diagnostics.Append(request.State.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
		return
	}
	err := r.client.delete(ctx, securityGroupsPath, state.Id.ValueString())
	if err != nil && !isNotFound(err) {
		response.Diagnostics.AddError(
			"Failed to delete security group",
			fmt.Sprintf("Failed to delete the security group '%s': %s", state.Id.ValueString(), err),
		)
	}
}

// ImportState is the implementation of the resource.ResourceWithImportState interface.
func (r *securityGroupResource) ImportState(ctx context.Context,
	request resource.ImportStateRequest, response *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), request, response)
}

// securityGroupWaitTimeout is the maximum time the creation and update of a security group wait for the firewall
// backend to apply the rules.
const securityGroupWaitTimeout = 2 * time.Minute

// securityGroupWaitInterval is the polling interval used while waiting for the rules to be applied.
const securityGroupWaitInterval = 5 * time.Second

// waitForReady polls the security group until the firewall backend has applied its rules, and returns the response.
func (r *securityGroupResource) waitForReady(ctx context.Context, id string) ([]byte, error) {
	deadline := time.Now().Add(securityGroupWaitTimeout)
	for {
		data, err := r.client.get(ctx, securityGroupsPath, id)
		if err != nil {
			return nil, fmt.Errorf("failed to read the security group state: %w", err)
		}
		var object struct {
			Status struct {
				State   string `json:"state"`
				Message string `json:"message"`
			} `json:"status"`
		}
		_ = json.Unmarshal(data, &object)
		switch object.Status.State {
		case "SECURITY_GROUP_STATE_READY":
			return data, nil
		case "SECURITY_GROUP_STATE_FAILED":
			return nil, fmt.Errorf("the security group failed: %s", object.Status.Message)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf(
				"timed out after %s, security group state is '%s'",
				securityGroupWaitTimeout, object.Status.State,
			)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(securityGroupWaitInterval):
		}
	}
}

// refresh copies the status of a response into the model. The spec and metadata stay from the plan or state: the
// server echoes references in their resolved, identifier-only form, which would drop the names the configuration
// set and make Terraform reject the apply result.
func (r *securityGroupResource) refresh(ctx context.Context, model *gen.SecurityGroupModel, data []byte) {
	var object struct {
		Status json.RawMessage `json:"status"`
	}
	_ = json.Unmarshal(data, &object)
	model.Status = valueOfJSON(ctx, object.Status, gen.StatusValue{})
	if value, ok := settle(ctx, model.Metadata).(gen.MetadataValue); ok {
		model.Metadata = value
	}
	// The configuration leaves rule ports and reference identifiers unset: their planned values are unknown,
	// and the framework doesn't allow unknown values in the state:
	if value, ok := settle(ctx, model.Spec).(gen.SpecValue); ok {
		model.Spec = value
	}
}

// buildBody builds the JSON request body for the create and update operations from the plan.
func (r *securityGroupResource) buildBody(ctx context.Context,
	plan gen.SecurityGroupModel) (map[string]any, error) {
	object, diags := plan.Spec.ToObjectValue(ctx)
	if diags.HasError() {
		return nil, fmt.Errorf("failed to encode the spec: %v", diags)
	}
	terraformValue, err := object.ToTerraformValue(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to encode the spec: %w", err)
	}
	encoded, err := terraformToJSON(ctx, terraformValue)
	if err != nil {
		return nil, fmt.Errorf("failed to encode the spec: %w", err)
	}
	spec, ok := encoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the spec didn't encode to an object")
	}
	metadata := map[string]any{
		"name": plan.Metadata.Name.ValueString(),
	}
	if !plan.Metadata.Tenant.IsNull() && !plan.Metadata.Tenant.IsUnknown() {
		metadata["tenant"] = plan.Metadata.Tenant.ValueString()
	} else if r.client.DefaultTenant != "" {
		metadata["tenant"] = r.client.DefaultTenant
	}
	if !plan.Metadata.Labels.IsNull() && !plan.Metadata.Labels.IsUnknown() {
		metadata["labels"] = stringMap(plan.Metadata.Labels)
	}
	return map[string]any{
		"metadata": metadata,
		"spec":     spec,
	}, nil
}
