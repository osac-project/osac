package controller

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestClusterOrderLabelMatchesAAP guards the operator/AAP contract. The
// operator stamps the working namespace with osacClusterOrderNameLabel and the
// CaaS playbooks resolve that namespace by cluster_order_label, so both sides
// must agree on the key.
func TestClusterOrderLabelMatchesAAP(t *testing.T) {
	const path = "../../../osac-aap/group_vars/all/osac_common_labels.yaml"

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	var labels map[string]string
	if err := yaml.Unmarshal(raw, &labels); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	if got := labels["cluster_order_label"]; got != osacClusterOrderNameLabel {
		t.Fatalf("cluster_order_label in %s is %q but the operator uses %q",
			path, got, osacClusterOrderNameLabel)
	}
}
