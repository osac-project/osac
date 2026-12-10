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
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// ErrHostLookup is a transient DNS failure during SSRF checks.
var ErrHostLookup = errors.New("webhook_url host lookup failed")

// ValidateURL enforces the subscription webhook SSRF policy: HTTPS only, no
// userinfo, and the hostname must resolve only to public addresses.
func ValidateURL(raw string) error {
	_, err := LookupPublicIPsForURL(raw)
	return err
}

// LookupPublicIPsForURL parses a webhook URL and returns its public resolved IPs.
func LookupPublicIPsForURL(raw string) ([]net.IP, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("webhook_url is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid webhook_url: %w", err)
	}
	if parsed.Scheme != "https" {
		return nil, fmt.Errorf("webhook_url must use https")
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("webhook_url host is required")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("webhook_url must not contain userinfo")
	}
	host := parsed.Hostname()
	if host == "" {
		return nil, fmt.Errorf("webhook_url host is required")
	}
	return LookupPublicIPs(host)
}

// LookupPublicIPs resolves host and rejects any blocked address.
func LookupPublicIPs(host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedIP(ip) {
			return nil, fmt.Errorf("webhook_url host is not a public address")
		}
		return []net.IP{ip}, nil
	}
	addrs, err := net.LookupIP(host)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHostLookup, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: host did not resolve", ErrHostLookup)
	}
	out := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if IsBlockedIP(addr) {
			return nil, fmt.Errorf("webhook_url host resolves to a non-public address")
		}
		out = append(out, addr)
	}
	return out, nil
}

// IsBlockedIP reports whether ip is unsuitable as a webhook destination
// (loopback, private, link-local, multicast, unspecified, CGNAT, cloud metadata).
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsPrivate() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// CGNAT 100.64.0.0/10
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		// Cloud metadata IPv4
		if v4[0] == 169 && v4[1] == 254 && v4[2] == 169 && v4[3] == 254 {
			return true
		}
	}
	return false
}
