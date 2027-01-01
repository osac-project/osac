/*
Copyright (c) 2026 Red Hat, Inc.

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

package deployed

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
)

func TestSettingsSafety(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*settings)
	}{
		{"explicit configuration", func(*settings) {}},
		{"missing context", func(c *settings) { c.Context = "" }},
		{"missing observer", func(c *settings) { c.Observer = "" }},
		{"ambient namespace", func(c *settings) { c.Namespace = "" }},
		{"missing service account", func(c *settings) { c.ServiceAccount = "" }},
		{"relative journal", func(c *settings) { c.JournalDirectory = "relative" }},
		{"missing tier", func(c *settings) { c.StorageTier = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := NewWithT(t)
			directory := t.TempDir()
			g.Expect(os.Chmod(directory, 0700)).To(Succeed())
			path := filepath.Join(directory, "settings.json")
			token := filepath.Join(directory, "token")
			g.Expect(os.WriteFile(token, []byte("test-token"), 0600)).To(Succeed())
			config := settings{Kubeconfig: "explicit", Context: "explicit", Namespace: "fixture", Deployment: "controller",
				Container: "controller", ServiceAccount: "controller", APIAddress: "api.invalid:443", TokenFile: token,
				Observer: "tenant-observer", Tenant: "tenant", SpecFile: "spec.json", StorageTier: "existing-tier", BootSizeGiB: 1, JournalDirectory: directory}
			test.edit(&config)
			g.Expect(writeCheckpoint(path, config)).To(Succeed())
			loaded, err := loadSettings(path)
			if test.name == "explicit configuration" {
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(loaded).To(Equal(config))
			} else {
				g.Expect(err).To(HaveOccurred())
			}
		})
	}
}

func TestPrivateCheckpoint(t *testing.T) {
	g := NewWithT(t)
	path := filepath.Join(t.TempDir(), "ownership.json")
	g.Expect(writeCheckpoint(path, map[string]string{"vm": "owned-id"})).To(Succeed())
	g.Expect(writeCheckpoint(path, map[string]string{"vm": "owned-id", "state": "deleted"})).To(Succeed())
	data, err := os.ReadFile(path)
	g.Expect(err).NotTo(HaveOccurred())
	var restored map[string]string
	g.Expect(json.Unmarshal(data, &restored)).To(Succeed())
	g.Expect(restored).To(Equal(map[string]string{"vm": "owned-id", "state": "deleted"}))
	info, err := os.Stat(path)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(info.Mode().Perm()).To(Equal(os.FileMode(0600)))
}
