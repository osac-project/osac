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
// writes next to imageURL and imageChecksum when the resolved DiskImage uses
// an HTTP(S) source. Any other value — for example a legacy registry source,
// even one paired with a tenant-supplied checksum — does not qualify for
// backends that require plain HTTP(S) images.
const imageSourceTypeHTTPURL = "http-url"

// sha256Pattern matches a SHA-256 digest as exactly 64 hexadecimal characters.
var sha256Pattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// rejectIncompatibleImage reports a provider-neutral rejection message when
// the inventory backend can only install HTTP(S)-source images and the image
// resolved by fulfillment-service does not qualify. It returns "" when
// provisioning may proceed.
//
// The rejection is terminal: once recorded, a later catalog change must not
// provision the instance on its own — the tenant already sees the failure.
// The caller records the message on the provisioning condition and stops
// before launching the provisioning job.
func (r *BareMetalInstanceReconciler) rejectIncompatibleImage(bmi *v1alpha1.BareMetalInstance) string {
	if cond := bmi.GetStatusCondition(v1alpha1.HostConditionProvisionTemplateComplete); cond != nil &&
		cond.Status == metav1.ConditionFalse &&
		cond.Reason == v1alpha1.HostConditionReasonUnsupportedDiskImage {
		return cond.Message
	}
	requirer, ok := r.InventoryClient.(inventory.ImageSourceRequirer)
	if !ok || !requirer.RequiresHTTPImageSource() {
		return ""
	}
	if err := validateHTTPImageParameters(bmi.Spec.TemplateParameters); err != nil {
		return err.Error()
	}
	return ""
}

// validateHTTPImageParameters checks the template parameters written by
// fulfillment-service against a backend requirement to install images from a
// plain HTTP(S) URL with a SHA-256 checksum: the image must be resolved from
// an http-url source type and carry a well-formed URL and checksum. Tenant
// template parameters cannot satisfy the requirement for any other source
// type.
func validateHTTPImageParameters(templateParameters string) error {
	if templateParameters == "" {
		return fmt.Errorf("no disk image was resolved for the instance")
	}
	var params struct {
		ImageURL        string `json:"imageURL"`
		ImageChecksum   string `json:"imageChecksum"`
		ImageSourceType string `json:"imageSourceType"`
	}
	if err := json.Unmarshal([]byte(templateParameters), &params); err != nil {
		return fmt.Errorf("template parameters are not valid JSON: %w", err)
	}
	if params.ImageSourceType != imageSourceTypeHTTPURL {
		source := params.ImageSourceType
		if source == "" {
			source = "unknown"
		}
		return fmt.Errorf("the disk image source %q cannot be installed on the requested host class", source)
	}
	parsed, err := url.Parse(params.ImageURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return fmt.Errorf("the resolved image URL is not a valid HTTP(S) URL")
	}
	if !sha256Pattern.MatchString(params.ImageChecksum) {
		return fmt.Errorf("the resolved image checksum is not a valid SHA-256 digest")
	}
	return nil
}
