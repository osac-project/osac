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
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestValidateURLRejectsUnsafe(t *testing.T) {
	cases := []string{
		"",
		"http://hooks.example.com/osac",
		"https://127.0.0.1/hook",
		"https://10.0.0.5/hook",
		"https://169.254.169.254/latest",
		"https://100.64.1.1/hook",
		"https://198.18.0.1/hook",
		"https://198.19.255.255/hook",
	}
	for _, raw := range cases {
		if err := ValidateURL(context.Background(), raw); err == nil {
			t.Fatalf("expected error for %q", raw)
		}
	}
}

func TestValidateURLAcceptsPublicIP(t *testing.T) {
	if err := ValidateURL(context.Background(), "https://8.8.8.8/osac"); err != nil {
		t.Fatalf("expected public IP URL to pass: %v", err)
	}
}

func TestIsBlockedIP(t *testing.T) {
	if !IsBlockedIP(net.ParseIP("127.0.0.1")) {
		t.Fatal("loopback should be blocked")
	}
	if !IsBlockedIP(net.ParseIP("198.18.0.1")) {
		t.Fatal("benchmarking range should be blocked")
	}
	if IsBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public IP should not be blocked")
	}
}

func TestLookupPublicIPsHonorsCanceledContext(t *testing.T) {
	orig := lookupIPAddr
	t.Cleanup(func() { lookupIPAddr = orig })
	lookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := LookupPublicIPs(ctx, "unused.example")
	if err == nil {
		t.Fatal("expected canceled context to fail lookup")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if !errors.Is(err, ErrHostLookup) {
		t.Fatalf("expected ErrHostLookup wrap, got %v", err)
	}
}

func TestWithDNSDeadlineAddsTimeout(t *testing.T) {
	ctx, cancel := withDNSDeadline(context.Background())
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("expected deadline when parent has none")
	}
	if time.Until(deadline) > dnsLookupTimeout {
		t.Fatalf("deadline too far: %v", time.Until(deadline))
	}
}
