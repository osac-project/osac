/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package workloadcluster

import (
	"testing"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestWorkloadClusterSpecProjectsAutoDiscovered(t *testing.T) {
	spec := privatev1.WorkloadClusterSpec_builder{
		MaasSpokeConfig: privatev1.MaasSpokeConfig_builder{
			AutoDiscovered: true,
		}.Build(),
	}.Build()

	projected := workloadClusterSpec(spec)
	if projected.MaasSpokeConfig == nil || !projected.MaasSpokeConfig.AutoDiscovered {
		t.Fatal("auto-discovered setting was not projected to the WorkloadCluster CR")
	}
}
