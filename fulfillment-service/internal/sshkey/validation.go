/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

// Package sshkey validates SSH public keys and their Secret data.
package sshkey

import (
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// Bundle limits mirrored by the AAP-side ssh_public_key_bundle filter and
// the CLI/UI guidance.
const (
	MaxBundleBytes = 16 * 1024
	MaxBundleKeys  = 10
)

// allowedBundleKeyTypes lists the only authorized leading types a bundle
// entry may declare; they must also match the parsed key material.
var allowedBundleKeyTypes = map[string]struct{}{
	"ssh-rsa":             {},
	"ssh-ed25519":         {},
	"ecdsa-sha2-nistp256": {},
	"ecdsa-sha2-nistp384": {},
	"ecdsa-sha2-nistp521": {},
}

// ValidationError identifies invalid SSH key material without coupling callers to an API transport.
type ValidationError struct {
	reason string
	cause  error
}

func (e *ValidationError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %v", e.reason, e.cause)
	}
	return e.reason
}

func (e *ValidationError) Unwrap() error {
	return e.cause
}

// ValidateOpenSSHPublicKey checks that key contains one authorized OpenSSH public key.
func ValidateOpenSSHPublicKey(key string) error {
	_, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(key))
	if err != nil {
		return &ValidationError{reason: "invalid OpenSSH public key", cause: err}
	}
	if len(rest) > 0 {
		return &ValidationError{reason: "invalid OpenSSH public key: unexpected trailing content"}
	}
	return nil
}

// ValidateSSHKeySecretData checks the Secret type, required data, and OpenSSH key syntax.
func ValidateSSHKeySecretData(secretType privatev1.SecretType, data map[string][]byte) error {
	if secretType != privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY {
		return &ValidationError{reason: fmt.Sprintf(
			"secret type %s is invalid for an SSH public-key Secret; expected %s",
			secretType,
			privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
		)}
	}

	publicKey := data["public_key"]
	if len(publicKey) == 0 {
		return &ValidationError{reason: "SSH public-key Secret must contain a non-empty 'public_key' entry"}
	}
	return ValidateOpenSSHPublicKey(string(publicKey))
}

// ValidateOpenSSHPublicKeyBundle checks that value holds one OpenSSH public
// key or a bundle of LF- or CRLF-separated keys. A single-entry value keeps
// the exact single-key semantics of ValidateOpenSSHPublicKey. Multi-entry
// bundles require every entry to declare an allowed leading key type that
// matches its parsed material: authorized_keys options are rejected. Errors
// name the offending line number and never echo key material.
func ValidateOpenSSHPublicKeyBundle(value string) error {
	if len(value) > MaxBundleBytes {
		return &ValidationError{reason: fmt.Sprintf(
			"SSH public-key bundle exceeds the %d-byte limit", MaxBundleBytes)}
	}
	if err := rejectControlCharacters(value); err != nil {
		return err
	}

	// Split the raw value so error messages carry the original physical
	// line numbers, then interpret CRLF pairs as line separators and trim
	// surrounding whitespace; blank lines are legal filler.
	rawLines := strings.Split(value, "\n")
	type entry struct {
		number int
		line   string
	}
	var entries []entry
	for i, raw := range rawLines {
		line := strings.Trim(strings.TrimRight(raw, "\r"), " \t")
		if line == "" {
			continue
		}
		entries = append(entries, entry{number: i + 1, line: line})
	}
	if len(entries) == 0 {
		return &ValidationError{reason: "SSH public-key bundle contains no public keys"}
	}
	if len(entries) > MaxBundleKeys {
		return &ValidationError{reason: fmt.Sprintf(
			"SSH public-key bundle holds more than %d keys", MaxBundleKeys)}
	}
	if len(entries) == 1 {
		// A single key keeps the historical single-key semantics
		// (ssh.ParseAuthorizedKey tolerates a leading options field).
		return ValidateOpenSSHPublicKey(entries[0].line)
	}

	for _, e := range entries {
		fields := strings.Fields(e.line)
		declared := fields[0]
		if _, ok := allowedBundleKeyTypes[declared]; !ok {
			return &ValidationError{reason: fmt.Sprintf(
				"SSH public-key bundle: line %d: invalid OpenSSH public key: "+
					"authorized_keys options and unsupported key types are not allowed",
				e.number)}
		}
		pub, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(e.line))
		if err != nil {
			// x/crypto error strings never embed the key material.
			return &ValidationError{reason: fmt.Sprintf(
				"SSH public-key bundle: line %d: invalid OpenSSH public key: %v",
				e.number, err)}
		}
		if len(rest) > 0 {
			return &ValidationError{reason: fmt.Sprintf(
				"SSH public-key bundle: line %d: invalid OpenSSH public key: "+
					"unexpected trailing content", e.number)}
		}
		if pub.Type() != declared {
			return &ValidationError{reason: fmt.Sprintf(
				"SSH public-key bundle: line %d: invalid OpenSSH public key: "+
					"key type does not match its key material", e.number)}
		}
	}
	return nil
}

// rejectControlCharacters refuses NUL bytes, lone carriage returns and any
// other control characters outside line separator duties and token spacing.
func rejectControlCharacters(value string) error {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '\n' || c == '\t' {
			continue
		}
		if c == '\r' {
			// Carriage returns are only legal as CRLF line endings; a lone
			// carriage return embeds data in one line and is reported with
			// its physical line number.
			if i+1 < len(value) && value[i+1] == '\n' {
				continue
			}
			line := 1 + strings.Count(value[:i], "\n")
			return &ValidationError{reason: fmt.Sprintf(
				"SSH public-key bundle: line %d: invalid OpenSSH public key: "+
					"embedded carriage return", line)}
		}
		if c < 0x20 || c == 0x7f {
			line := 1 + strings.Count(value[:i], "\n")
			return &ValidationError{reason: fmt.Sprintf(
				"SSH public-key bundle: line %d: invalid OpenSSH public key: "+
					"control characters are not allowed", line)}
		}
	}
	return nil
}

// ValidateSSHKeySecretDataBundle mirrors ValidateSSHKeySecretData but accepts
// a bundle of public keys in the 'public_key' entry. Registration uses this
// tolerant form; per-consumer admission (clusters, bare-metal instances,
// compute instances) still decides bundle acceptance on its own.
func ValidateSSHKeySecretDataBundle(secretType privatev1.SecretType, data map[string][]byte) error {
	if secretType != privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY {
		return &ValidationError{reason: fmt.Sprintf(
			"secret type %s is invalid for an SSH public-key Secret; expected %s",
			secretType,
			privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
		)}
	}

	publicKey := data["public_key"]
	if len(publicKey) == 0 {
		return &ValidationError{reason: "SSH public-key Secret must contain a non-empty 'public_key' entry"}
	}
	return ValidateOpenSSHPublicKeyBundle(string(publicKey))
}
