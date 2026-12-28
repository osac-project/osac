/*
Copyright 2026.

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

package controller

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/osac-project/osac/bare-metal-fulfillment-operator/api/v1alpha1"
	"github.com/osac-project/osac/bare-metal-fulfillment-operator/internal/inventory"
)

// imageSourceTypeHTTPURL is the imageSourceType value fulfillment-service
// writes for a DiskImage resolved from an HTTP(S) URL.
const imageSourceTypeHTTPURL = "http-url"

// sha256Pattern matches a SHA-256 digest as 64 hexadecimal characters.
var sha256Pattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// A rejected instance stays failed even if the catalog changes later.
func (r *BareMetalInstanceReconciler) checkImage(bmi *v1alpha1.BareMetalInstance) bool {
	if cond := bmi.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete); cond != nil &&
		cond.Status == metav1.ConditionFalse && cond.Reason == v1alpha1.HostConditionReasonUnsupportedDiskImage {
		bmi.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		return false
	}
	requirer, ok := r.InventoryClient.(inventory.ImageSourceRequirer)
	if !ok || !requirer.RequiresHTTPImageSource() {
		return true
	}
	if err := validateHTTPImageParameters(bmi.Spec.TemplateParameters); err != nil {
		bmi.Status.Phase = v1alpha1.BareMetalInstancePhaseFailed
		bmi.SetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete, metav1.ConditionFalse,
			v1alpha1.HostConditionReasonUnsupportedDiskImage, err.Error())
		return false
	}
	return true
}

// Match the exact keys consumed by the provisioning playbook.
func validateHTTPImageParameters(templateParameters string) error {
	if templateParameters == "" {
		return fmt.Errorf("no disk image was resolved for the instance")
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(templateParameters), &params); err != nil {
		return fmt.Errorf("template parameters are not valid JSON: %w", err)
	}
	source, _ := params["imageSourceType"].(string)
	if source != imageSourceTypeHTTPURL {
		if source != "registry" {
			source = "unknown"
		}
		return fmt.Errorf("the disk image source %q cannot be installed on the requested host class", source)
	}
	rawURL, _ := params["imageURL"].(string)
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return fmt.Errorf("the resolved image URL is not a valid HTTP(S) URL")
	}
	checksum, _ := params["imageChecksum"].(string)
	if !sha256Pattern.MatchString(checksum) {
		return fmt.Errorf("the resolved image checksum is not a valid SHA-256 digest")
	}
	if _, hasKey := params["sshPublicKey"]; hasKey {
		boot, _ := params["imageFirstBoot"].(map[string]any)
		if format, _ := boot["format"].(string); format == "" {
			return fmt.Errorf("the disk image needs a first-boot format to install an SSH key")
		}
	}
	return nil
}
