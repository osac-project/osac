/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package oauth

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ClientID is configured either inline or as a file projected into the pod.
type ClientID struct {
	Value string
	File  string
}

// Validate requires exactly one ID source without opening the file. The label
// names the setting in each caller, for example "keycloak client ID".
func (id ClientID) Validate(label string) error {
	switch {
	case id.Value != "" && id.File != "":
		return fmt.Errorf("inline %s and %s file are mutually exclusive", label, label)
	case id.Value == "" && id.File == "":
		return fmt.Errorf("%s is mandatory", label)
	default:
		return nil
	}
}

// Resolve reads the current identifier for a grant or a Vault role binding.
func (id ClientID) Resolve() (string, error) {
	if id.File == "" {
		return id.Value, nil
	}
	return credentialFile(id.File).read("client identifier")
}

const maxCredentialFileSize = 1 << 20 // 1 MiB

type credentialFile string

// read reads a client credential without caching its value. It follows
// symlinks because Kubernetes projects Secret volumes as a "..data" symlink
// chain, and validates the descriptor that is actually read. Non-regular files
// are rejected and the read is bounded, so a misconfigured path cannot
// allocate unbounded memory. The pre-open Stat resolves symlinks and avoids a
// blocking open(2) for a path that is already a FIFO, while the descriptor Stat
// remains authoritative for the bytes actually read. The configured path and
// its symlink targets must be owned by trusted administrators: a path swapped
// between the checks can still block the open.
func (path credentialFile) read(label string) (string, error) {
	cleanPath := filepath.Clean(string(path))
	info, err := os.Stat(cleanPath)
	if err != nil {
		return "", fmt.Errorf("failed to read %s file: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("failed to read %s file: '%s' is not a regular file", label, path)
	}
	file, err := os.Open(cleanPath)
	if err != nil {
		return "", fmt.Errorf("failed to read %s file: %w", label, err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return "", fmt.Errorf("failed to read %s file: %w", label, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("failed to read %s file: '%s' is not a regular file", label, path)
	}
	if size := info.Size(); size > maxCredentialFileSize {
		return "", fmt.Errorf("'%s' is %d bytes, exceeding the maximum %s file size (%d bytes)",
			path, size, label, maxCredentialFileSize)
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxCredentialFileSize+1))
	if data != nil {
		defer clear(data)
	}
	if readErr != nil {
		return "", fmt.Errorf("failed to read %s file: %w", label, readErr)
	}
	if len(data) > maxCredentialFileSize {
		return "", fmt.Errorf("'%s' is at least %d bytes, exceeding the maximum %s file size (%d bytes)",
			path, len(data), label, maxCredentialFileSize)
	}
	value := bytes.TrimSpace(data)
	if len(value) == 0 {
		return "", fmt.Errorf("%s file is empty", label)
	}
	return string(value), nil
}
