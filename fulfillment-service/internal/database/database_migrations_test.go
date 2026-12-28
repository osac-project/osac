/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package database

import (
	"fmt"
	"io/fs"
	"regexp"
	"testing/fstest"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migration catalog", func() {
	It("has unique, valid migration versions", func() {
		source, err := fs.Sub(migrationsFS, "migrations")
		Expect(err).NotTo(HaveOccurred())
		Expect(checkCatalog(source)).To(Succeed())
	})

	It("rejects colliding timestamps and invalid calendar dates", func() {
		source := fstest.MapFS{
			"20261222110000_one.up.sql": {},
			"20261222110000_two.up.sql": {},
		}
		Expect(checkCatalog(source)).To(MatchError(ContainSubstring("share version")))
		Expect(checkCatalog(fstest.MapFS{"1_old_number.up.sql": {}})).To(HaveOccurred())
		Expect(checkCatalog(fstest.MapFS{"20260230110000_bad_date.up.sql": {}})).
			To(MatchError(ContainSubstring("expected a YYYYMMDDHHMMSS UTC version")))
	})

	It("identifies migrations by version rather than description", func() {
		Expect(checkCatalog(fstest.MapFS{
			"20261222100000_refresh_roles.up.sql": {},
			"20261222110000_refresh_roles.up.sql": {},
		})).To(Succeed())
	})
})

var migrationFilename = regexp.MustCompile(`^([0-9]{14})_[a-z][a-z0-9_]*[a-z0-9]\.up\.sql$`)

// checkCatalog validates the names and numeric versions of the embedded migration files.
func checkCatalog(source fs.FS) error {
	files, err := fs.Glob(source, "*.sql")
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("empty migration catalog")
	}
	numbers := map[string]string{}
	for _, file := range files {
		parts := migrationFilename.FindStringSubmatch(file)
		if parts == nil {
			return fmt.Errorf("invalid migration filename: %s", file)
		}
		version := parts[1]
		if _, err := time.Parse("20060102150405", version); err != nil {
			return fmt.Errorf("%s: expected a YYYYMMDDHHMMSS UTC version: %w", file, err)
		}
		if previous, ok := numbers[version]; ok {
			return fmt.Errorf("%s and %s share version %s", previous, file, version)
		}
		numbers[version] = file
	}
	return nil
}
