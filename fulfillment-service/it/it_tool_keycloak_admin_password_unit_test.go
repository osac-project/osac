/*
Copyright (c) 2026 Red Hat Inc.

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

package it

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeycloakMasterAdminPassword(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		t.Setenv(keycloakMasterAdminPasswordFileEnv, "")

		password, err := keycloakMasterAdminPassword()
		if err != nil {
			t.Fatalf("keycloakMasterAdminPassword() error = %v", err)
		}
		if password != "admin" {
			t.Fatalf("password = %q, want the local fixture default", password)
		}
	})

	t.Run("file override", func(t *testing.T) {
		passwordFile := filepath.Join(t.TempDir(), "admin-password")
		if err := os.WriteFile(passwordFile, []byte("ci-password\n"), 0o600); err != nil {
			t.Fatalf("write password file: %v", err)
		}
		t.Setenv(keycloakMasterAdminPasswordFileEnv, passwordFile)

		password, err := keycloakMasterAdminPassword()
		if err != nil {
			t.Fatalf("keycloakMasterAdminPassword() error = %v", err)
		}
		if password != "ci-password" {
			t.Fatalf("password = %q, want file contents without surrounding whitespace", password)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		t.Setenv(keycloakMasterAdminPasswordFileEnv, filepath.Join(t.TempDir(), "missing"))

		if _, err := keycloakMasterAdminPassword(); err == nil {
			t.Fatal("keycloakMasterAdminPassword() error = nil, want a file read error")
		}
	})

	t.Run("empty file", func(t *testing.T) {
		passwordFile := filepath.Join(t.TempDir(), "admin-password")
		if err := os.WriteFile(passwordFile, []byte(" \n"), 0o600); err != nil {
			t.Fatalf("write password file: %v", err)
		}
		t.Setenv(keycloakMasterAdminPasswordFileEnv, passwordFile)

		if _, err := keycloakMasterAdminPassword(); err == nil {
			t.Fatal("keycloakMasterAdminPassword() error = nil, want an empty-file error")
		}
	})
}
