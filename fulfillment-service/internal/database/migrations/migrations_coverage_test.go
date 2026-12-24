/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package migrations

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dustin/go-humanize/english"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migrations test coverage", func() {
	It("Each migration has a corresponding test file", func() {
		// Migrations that predate the testing mechanism and don't have tests yet. New migrations should not be
		// added to this list.
		excludedMigrationFiles := map[string]bool{
			"20250509073357_public_schema":                                true,
			"20250509073358_private_schema":                               true,
			"20250509073359_data":                                         true,
			"20250612124958_merge_public_and_private_data":                true,
			"20250701065713_add_finalizers":                               true,
			"20250703135756_create_host_classes_tables":                   true,
			"20250703135757_merge_cluster_order_and_cluster":              true,
			"20250723170011_add_notifications_table":                      true,
			"20250903201954_create_virtual_machine_templates_tables":      true,
			"20250903201955_create_virtual_machines_tables":               true,
			"20250909094349_add_creators":                                 true,
			"20250910115918_add_tenants":                                  true,
			"20250916084239_create_hosts_tables":                          true,
			"20251103200349_add_name":                                     true,
			"20251218083553_rename_virtual_machines_to_compute_instances": true,
			"20251218083554_rename_vm_templates_to_ci_templates":          true,
			"20260130181043_add_labels":                                   true,
			"20260130181044_add_annotations":                              true,
			"20260309123725_create_network_classes_tables":                true,
			"20260309123726_create_virtual_networks_tables":               true,
			"20260309123727_create_subnets_tables":                        true,
			"20260309123728_create_security_groups_tables":                true,
			"20260403185835_drop_hosts_tables":                            true,
			"20260407092737_create_leases_tables":                         true,
			"20260407195750_add_version":                                  true,
			"20260407210729_create_archived_leases_table":                 true,
			"20260414134542_rename_host_classes_to_host_types":            true,
			"20260422190845_create_organizations_tables":                  true,
			"20260422212524_create_users_tables":                          true,
			"20260423192050_create_public_ip_pools_tables":                true,
			"20260424170827_create_public_ips_tables":                     true,
			"20260425172422_add_network_classes_is_default_index":         true,
			"20260430110445_create_roles_tables":                          true,
			"20260430110446_create_role_bindings_tables":                  true,
			"20260504194617_add_public_ips_compute_instance_unique_index": true,
			"20260504194618_drop_archived_public_ips_indexes":             true,
			"20260512095512_create_catalog_items_tables":                  true,
			"20260518132402_create_public_ip_attachments_tables":          true,
		}

		// Find all migration files:
		migrationFiles, err := filepath.Glob("*.up.sql")
		Expect(err).ToNot(HaveOccurred())
		Expect(migrationFiles).ToNot(BeEmpty())
		sort.Strings(migrationFiles)

		// Check that each migration has a test file:
		var badMigrationFiles []string
		for _, migrationFile := range migrationFiles {
			migrationName := strings.TrimSuffix(migrationFile, ".up.sql")
			if excludedMigrationFiles[migrationName] {
				continue
			}
			testFile := migrationName + "_test.go"
			_, err := os.Stat(testFile)
			if errors.Is(err, os.ErrNotExist) {
				badMigrationFiles = append(badMigrationFiles, migrationFile)
				continue
			}
			Expect(err).ToNot(HaveOccurred())
		}
		if len(badMigrationFiles) > 0 {
			badMigrationList := make([]string, len(badMigrationFiles))
			for i, migrationFile := range badMigrationFiles {
				badMigrationList[i] = fmt.Sprintf("'%s'", migrationFile)
			}
			if len(badMigrationList) == 1 {
				Fail(fmt.Sprintf(
					"Migration file %s doesn't have a corresponding test file",
					badMigrationList[0],
				))
			} else {
				Fail(fmt.Sprintf(
					"Migration files %s don't have corresponding test file",
					english.WordSeries(badMigrationList, "and"),
				))
			}
		}
	})
})
