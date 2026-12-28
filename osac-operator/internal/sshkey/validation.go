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

// Package sshkey validates SSH public-key material consumed by the operator.
package sshkey

import (
	"errors"
	"strings"

	"golang.org/x/crypto/ssh"
)

var errInvalidOpenSSHPublicKey = errors.New("invalid OpenSSH public key")

// ValidateOpenSSHPublicKey requires one authorized OpenSSH public key and no
// trailing key material. It does not include the supplied key in its errors.
func ValidateOpenSSHPublicKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errInvalidOpenSSHPublicKey
	}
	if _, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(key)); err != nil || len(rest) != 0 {
		return errInvalidOpenSSHPublicKey
	}
	return nil
}
