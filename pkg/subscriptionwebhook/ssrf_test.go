/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package subscriptionwebhook

import (
	"net"
	"testing"
)

func TestValidateURLRejectsUnsafe(t *testing.T) {
	cases := []string{
		"",
		"http://hooks.example.com/osac",
		"https://127.0.0.1/hook",
		"https://10.0.0.5/hook",
		"https://169.254.169.254/latest",
		"https://100.64.1.1/hook",
		"https://user:pass@hooks.example.com/osac",
	}
	for _, raw := range cases {
		if err := ValidateURL(raw); err == nil {
			t.Fatalf("expected error for %q", raw)
		}
	}
}

func TestValidateURLAcceptsPublicIP(t *testing.T) {
	if err := ValidateURL("https://8.8.8.8/osac"); err != nil {
		t.Fatalf("expected public IP URL to pass: %v", err)
	}
}

func TestIsBlockedIP(t *testing.T) {
	if !IsBlockedIP(net.ParseIP("127.0.0.1")) {
		t.Fatal("loopback should be blocked")
	}
	if IsBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public IP should not be blocked")
	}
}
