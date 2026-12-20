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

import "testing"

func TestValidateOpenSSHPublicKey(t *testing.T) {
	const validKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIG8K1ZuSC7tmzxD5LJJXwkCfStVEjzXWYCFhJaLBxWAn test@example.com"

	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{name: "one authorized key", key: validKey},
		{name: "surrounding whitespace", key: "\n " + validKey + " \r\n"},
		{name: "empty key", wantErr: true},
		{name: "malformed key", key: "not-a-valid-public-key", wantErr: true},
		{name: "multiple keys", key: validKey + "\n" + validKey, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateOpenSSHPublicKey(test.key)
			if (err != nil) != test.wantErr {
				t.Fatalf("ValidateOpenSSHPublicKey() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}
