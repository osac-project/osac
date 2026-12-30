/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
    10|"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cevent

import (
	"fmt"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// SeverityFromSegment maps a CloudEvent severity extension to NotificationSeverity.
func SeverityFromSegment(segment string) (privatev1.NotificationSeverity, error) {
	switch segment {
	case "info":
		return privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO, nil
	case "warning":
		return privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_WARNING, nil
	case "critical":
		return privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_CRITICAL, nil
	default:
		return 0, fmt.Errorf("unsupported severity %q", segment)
	}
}

// ScopeFromSegment maps an announcement envelope scope segment to
// NotificationScope.
func ScopeFromSegment(segment string) (privatev1.NotificationScope, error) {
	switch segment {
	case ScopeTenant:
		return privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, nil
	case ScopePlatform:
		return privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, nil
	default:
		return 0, fmt.Errorf("unsupported announcement scope %q", segment)
	}
}

// MapResource maps CE data.resource into a non-local NotificationObjectReference.
// CE wire only carries object ids. Tenant comes from the accepted event.
func MapResource(tenant string, resource *Resource) *privatev1.NotificationObjectReference {
	if resource == nil {
		return nil
	}
	out := &privatev1.NotificationObjectReference{}
	switch {
	case resource.Cluster != nil && resource.Cluster.ID != "":
		out.SetCluster(privatev1.ClusterReference_builder{
			Id: resource.Cluster.ID, Tenant: tenant,
		}.Build())
	case resource.ComputeInstance != nil && resource.ComputeInstance.ID != "":
		out.SetComputeInstance(privatev1.ComputeInstanceReference_builder{
			Id: resource.ComputeInstance.ID, Tenant: tenant,
		}.Build())
	case resource.VirtualNetwork != nil && resource.VirtualNetwork.ID != "":
		out.SetVirtualNetwork(privatev1.VirtualNetworkReference_builder{
			Id: resource.VirtualNetwork.ID, Tenant: tenant,
		}.Build())
	case resource.Subnet != nil && resource.Subnet.ID != "":
		out.SetSubnet(privatev1.SubnetReference_builder{
			Id: resource.Subnet.ID, Tenant: tenant,
		}.Build())
	case resource.ExternalIP != nil && resource.ExternalIP.ID != "":
		out.SetExternalIp(privatev1.ExternalIPReference_builder{
			Id: resource.ExternalIP.ID, Tenant: tenant,
		}.Build())
	case resource.BareMetal != nil && resource.BareMetal.ID != "":
		out.SetBareMetalInstance(privatev1.BareMetalInstanceReference_builder{
			Id: resource.BareMetal.ID, Tenant: tenant,
		}.Build())
	default:
		return nil
	}
	return out
}
