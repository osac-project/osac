/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package cluster

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	osacv1alpha1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
)

var _ = It("accepts a persisted automatic SecurityGroup omitted from a later update", func() {
	stored := &osacv1alpha1.ClusterNetworkAttachment{
		SubnetRef:         "subnet-1",
		SecurityGroupRefs: []string{"security-group-user", "security-group-auto"},
	}
	requested := &osacv1alpha1.ClusterNetworkAttachment{
		SubnetRef:         "subnet-1",
		SecurityGroupRefs: []string{"security-group-user"},
	}
	Expect(equivalentNetworkAttachment(stored, requested, "security-group-auto")).To(BeTrue())
	requested.SecurityGroupRefs[0] = "security-group-other"
	Expect(equivalentNetworkAttachment(stored, requested, "security-group-auto")).To(BeFalse())
	Expect(equivalentNetworkAttachment(stored, requested, "security-group-other")).To(BeFalse())
})
