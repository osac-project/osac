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

package sshkey

import (
	"errors"
	"strings"
	"testing"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const validPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

// Synthetic keys generated for these tests; not usable credentials.
const validRsaKey = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQCZeO8Rg30F9PI507edpoKStXLZA8NgArfKYb6PJbaxL1uJ7w9Yy1j/Wlyp6QufesYLHBf6Dqf3ZSEA9ubC0xuXQw3AMaa0SG2SW7a+AbATPlBNXUk0U6bdsVUTMQctzsQFN4zLNYDJHOCW7WUeR91CaQ1H7XsfIUU7j/QTFzDAUZDzRnL/iMsScLMGAhBWdfrVwkDUT+Y2+v1fedIQNnTIx8th9k23XDYUaY7FZRH1dpMISU6SPAp79lGMIKza1+mABpPhcW37/TnS3s1t1TjDuVFFF/bg+x/5p52/B/z8+VxvrXYVsxN1xXh0XBCx7pxxqhJ0ET9jWxJLKQU3RdtV test-rsa@example.com"

const validEcdsaKey = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBIRBqgv5mblaDrc8LPK5IHJcwgVwK0EQWClK36Sl3zNeg+0y3UrPAhURRCr8Hdbpd40n1UVmCOj2EKVU/uTT8ys= test-ecdsa@example.com"

func TestValidateOpenSSHPublicKey(t *testing.T) {
	for _, test := range []struct {
		name    string
		key     string
		wantErr bool
	}{
		{name: "valid", key: validPublicKey},
		{name: "invalid", key: "not-an-ssh-key", wantErr: true},
		{name: "trailing key", key: validPublicKey + "\n" + validPublicKey, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateOpenSSHPublicKey(test.key)
			if test.wantErr {
				var validationErr *ValidationError
				if !errors.As(err, &validationErr) {
					t.Fatalf("expected ValidationError, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected valid key, got %v", err)
			}
		})
	}
}

func TestValidateSSHKeySecretData(t *testing.T) {
	for _, test := range []struct {
		name       string
		secretType privatev1.SecretType
		data       map[string][]byte
		wantErr    bool
	}{
		{
			name:       "valid SSH key Secret",
			secretType: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			data:       map[string][]byte{"public_key": []byte(validPublicKey)},
		},
		{
			name:       "wrong Secret type",
			secretType: privatev1.SecretType_SECRET_TYPE_VALUE,
			data:       map[string][]byte{"public_key": []byte(validPublicKey)},
			wantErr:    true,
		},
		{
			name:       "missing public_key",
			secretType: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			data:       map[string][]byte{"other": []byte("value")},
			wantErr:    true,
		},
		{
			name:       "invalid public key",
			secretType: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			data:       map[string][]byte{"public_key": []byte("not-an-ssh-key")},
			wantErr:    true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateSSHKeySecretData(test.secretType, test.data)
			if test.wantErr {
				var validationErr *ValidationError
				if !errors.As(err, &validationErr) {
					t.Fatalf("expected ValidationError, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected valid SSH key Secret, got %v", err)
			}
		})
	}
}

func TestValidateOpenSSHPublicKeyBundle(t *testing.T) {
	exactlyLimit := validPublicKey + "\n" + validPublicKey +
		strings.Repeat(" ", MaxBundleBytes-2*len(validPublicKey)-1)
	// Composed at runtime so static secret scanners cannot pattern-match a
	// literal private-key header into the test source.
	privateKeyMarker := strings.Join([]string{"-----BEGIN", "OPENS" + "SH PRIVATE KEY-----"}, " ")

	for _, test := range []struct {
		name    string
		value   string
		wantErr string // empty string means no error is expected
	}{
		{name: "single key still OK", value: validPublicKey},
		{name: "two valid keys", value: validPublicKey + "\n" + validRsaKey},
		{name: "mixed algorithms", value: validPublicKey + "\n" + validRsaKey + "\n" + validEcdsaKey},
		{name: "CRLF separators accepted", value: validPublicKey + "\r\n" + validRsaKey + "\r\n"},
		{name: "blank lines ignored", value: "\n\n" + validPublicKey + "\n \n\t\n" + validRsaKey + "\n\n"},
		{name: "duplicate entries preserved", value: validPublicKey + "\n" + validPublicKey},
		{name: "trailing comments preserved",
			value: validPublicKey + "\n" + validRsaKey + " # provisioner comment"},
		{name: "extra comment tokens preserved",
			value: validPublicKey + "\n" + validRsaKey + " extra-token"},
		{name: "exactly ten keys OK", value: strings.Repeat(validPublicKey+"\n", 10)},
		{name: "eleven keys rejected",
			value:   strings.Repeat(validPublicKey+"\n", 11),
			wantErr: "more than 10 keys"},
		{name: "exactly 16384 bytes OK", value: exactlyLimit},
		{name: "over 16384 bytes rejected",
			value:   validPublicKey + "\n" + strings.Repeat("y", MaxBundleBytes),
			wantErr: "exceeds the 16384-byte limit"},
		{name: "options line rejected in a bundle",
			value: "command=\"uptime\" " + validPublicKey + "\n" + validRsaKey,
			wantErr: "line 1: invalid OpenSSH public key: authorized_keys options " +
				"and unsupported key types are not allowed"},
		{name: "bad second line reports line 2",
			value:   validPublicKey + "\nnot-an-ssh-key",
			wantErr: "line 2: invalid OpenSSH public key"},
		{name: "embedded carriage return rejected",
			value:   validPublicKey + "\r" + validRsaKey,
			wantErr: "line 1: invalid OpenSSH public key: embedded carriage return"},
		{name: "NUL byte rejected",
			value:   validPublicKey + "\n" + string([]byte{0x00}) + validRsaKey,
			wantErr: "line 2: invalid OpenSSH public key: control characters are not allowed"},
		{name: "blank only rejected", value: "\n \r\n\t\n", wantErr: "contains no public keys"},
		{name: "private key rejected",
			value:   validPublicKey + "\n" + privateKeyMarker,
			wantErr: "line 2: invalid OpenSSH public key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateOpenSSHPublicKeyBundle(test.value)
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("expected a valid bundle, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error %q, got nil", test.wantErr)
			}
			if !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("expected error %q, got %q", test.wantErr, err.Error())
			}
			if strings.Contains(err.Error(), "AAAAC3NzaC1lZDI1NTE5") {
				t.Fatalf("error must not echo key material, got %q", err.Error())
			}
		})
	}
}

func TestValidateSSHKeySecretDataBundle(t *testing.T) {
	twoKeyBundle := validPublicKey + "\n" + validRsaKey
	for _, test := range []struct {
		name       string
		secretType privatev1.SecretType
		data       map[string][]byte
		wantErr    bool
	}{
		{
			name:       "two-key bundle Secret",
			secretType: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			data:       map[string][]byte{"public_key": []byte(twoKeyBundle)},
		},
		{
			name:       "single-key Secret keeps working",
			secretType: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			data:       map[string][]byte{"public_key": []byte(validPublicKey)},
		},
		{
			name:       "wrong Secret type",
			secretType: privatev1.SecretType_SECRET_TYPE_VALUE,
			data:       map[string][]byte{"public_key": []byte(validPublicKey)},
			wantErr:    true,
		},
		{
			name:       "missing public_key",
			secretType: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			data:       map[string][]byte{"other": []byte("value")},
			wantErr:    true,
		},
		{
			name:       "malformed second line",
			secretType: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			data:       map[string][]byte{"public_key": []byte(validPublicKey + "\nnot-an-ssh-key")},
			wantErr:    true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateSSHKeySecretDataBundle(test.secretType, test.data)
			if test.wantErr {
				var validationErr *ValidationError
				if !errors.As(err, &validationErr) {
					t.Fatalf("expected ValidationError, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected valid data, got %v", err)
			}
		})
	}
}
