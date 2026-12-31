/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package utils

import (
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// PrimaryIPAddress returns the address of a compute instance's primary interface, or an empty string while it isn't
// known. The primary interface is the first network attachment. An instance without attachment statuses, as with
// provider networking disabled, has one interface, on the default pod network.
func PrimaryIPAddress(status *publicv1.ComputeInstanceStatus) string {
	if attachments := status.GetComputeNetworkAttachmentStatuses(); len(attachments) > 0 {
		return attachments[0].GetIpAddress()
	}
	for _, networkInterface := range status.GetInterfaces() {
		if address := networkInterface.GetIpAddress(); address != "" {
			return address
		}
	}
	return ""
}
