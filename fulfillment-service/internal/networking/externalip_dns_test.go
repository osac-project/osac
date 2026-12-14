/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package networking

import (
	"strings"
	"testing"
)

func TestExternalIPDNSName(t *testing.T) {
	const token = "k4m7s"
	const suffix = "access.example.com"

	valid48 := strings.Repeat("a", 47) + "9"
	valid49 := strings.Repeat("a", 48) + "9"
	valid63 := strings.Repeat("a", 62) + "9"
	invalid64 := strings.Repeat("a", 63) + "9"
	invalid63UnderscorePastLimit := strings.Repeat("a", 50) + "_" + strings.Repeat("a", 12)
	valid49ReservedPrefix := "a-" + strings.Repeat("b", 46) + "9"
	autoEIP := "auto-eip-0193a4b2-7c1e-7f30-8d56-2f96a8b132ce"

	cases := []struct {
		description string
		name        string
		token       string
		suffix      string
		wantFQDN    string
		wantReason  ExternalIPDNSReason
		wantPrefix  string
	}{
		{
			description: "exact reservation name composes verbatim",
			name:        "payments",
			token:       token,
			suffix:      suffix,
			wantFQDN:    "payments.k4m7s.access.example.com",
		},
		{
			description: "48-character name publishes at the boundary",
			name:        valid48,
			token:       token,
			suffix:      suffix,
			wantFQDN:    valid48 + "." + token + "." + suffix,
		},
		{
			description: "single-character name publishes",
			name:        "a",
			token:       token,
			suffix:      suffix,
			wantFQDN:    "a." + token + "." + suffix,
		},
		{
			description: "automatic allocation name publishes as plain input",
			name:        autoEIP,
			token:       token,
			suffix:      suffix,
			wantFQDN:    autoEIP + "." + token + "." + suffix,
		},
		{
			description: "project token composes from the input",
			name:        "payments",
			token:       "r2w6n",
			suffix:      suffix,
			wantFQDN:    "payments.r2w6n.access.example.com",
		},
		{
			description: "embedded reserved prefix remains eligible",
			name:        "team-a-web",
			token:       token,
			suffix:      suffix,
			wantFQDN:    "team-a-web." + token + "." + suffix,
		},
		{
			description: "prefix-like name without exact prefix match stays eligible",
			name:        "api-web",
			token:       token,
			suffix:      suffix,
			wantFQDN:    "api-web." + token + "." + suffix,
		},
		{
			description: "reserved prefix in the suffix does not affect eligibility",
			name:        "web",
			token:       token,
			suffix:      "cname-access.example.com",
			wantFQDN:    "web." + token + ".cname-access.example.com",
		},
		{
			description: "49-character name is too long",
			name:        valid49,
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSLabelTooLong,
		},
		{
			description: "63-character name is too long",
			name:        valid63,
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSLabelTooLong,
		},
		{
			description: "64-character name reports an invalid label, not too long",
			name:        invalid64,
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSInvalidLabel,
		},
		{
			description: "length takes precedence over reserved prefix",
			name:        valid49ReservedPrefix,
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSLabelTooLong,
		},
		{
			description: "invalid stored name reports an invalid label",
			name:        "build_07",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSInvalidLabel,
		},
		{
			description: "syntax is checked before length",
			name:        invalid63UnderscorePastLimit,
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSInvalidLabel,
		},
		{
			description: "uppercase stored name reports an invalid label",
			name:        "Web",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSInvalidLabel,
		},
		{
			description: "leading hyphen reports an invalid label",
			name:        "-web",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSInvalidLabel,
		},
		{
			description: "trailing hyphen reports an invalid label",
			name:        "web-",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSInvalidLabel,
		},
		{
			description: "empty stored name reports an invalid label",
			name:        "",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSInvalidLabel,
		},
		{
			description: "leading a- prefix is reserved",
			name:        "a-web",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSReservedPrefix,
			wantPrefix:  "a-",
		},
		{
			description: "leading aaaa- prefix is reserved",
			name:        "aaaa-web",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSReservedPrefix,
			wantPrefix:  "aaaa-",
		},
		{
			description: "leading cname- prefix is reserved",
			name:        "cname-web",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSReservedPrefix,
			wantPrefix:  "cname-",
		},
		{
			description: "leading ns- prefix is reserved",
			name:        "ns-web",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSReservedPrefix,
			wantPrefix:  "ns-",
		},
		{
			description: "leading external-dns- prefix is reserved",
			name:        "external-dns-web",
			token:       token,
			suffix:      suffix,
			wantReason:  ExternalIPDNSReservedPrefix,
			wantPrefix:  "external-dns-",
		},
	}

	for _, tc := range cases {
		t.Run(tc.description, func(t *testing.T) {
			got := DeriveExternalIPDNSName(tc.name, tc.token, tc.suffix)
			if got.FQDN != tc.wantFQDN || got.Reason != tc.wantReason || got.ReservedPrefix != tc.wantPrefix {
				t.Fatalf(
					"DeriveExternalIPDNSName(%q, %q, %q) = FQDN %q, reason %q, prefix %q; want FQDN %q, reason %q, prefix %q",
					tc.name, tc.token, tc.suffix,
					got.FQDN, got.Reason, got.ReservedPrefix,
					tc.wantFQDN, tc.wantReason, tc.wantPrefix,
				)
			}
		})
	}
}
