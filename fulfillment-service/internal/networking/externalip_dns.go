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
	"regexp"
	"strings"
)

// ExternalIPDNSReason identifies why a stored ExternalIP name cannot receive
// a managed DNS name. The zero value means the name is eligible.
type ExternalIPDNSReason string

const (
	// ExternalIPDNSInvalidLabel reports a stored name that is not a valid
	// lowercase DNS label.
	ExternalIPDNSInvalidLabel ExternalIPDNSReason = "InvalidDNSLabel"
	// ExternalIPDNSLabelTooLong reports a valid name longer than the
	// publishable label limit.
	ExternalIPDNSLabelTooLong ExternalIPDNSReason = "DNSLabelTooLong"
	// ExternalIPDNSReservedPrefix reports a name that starts with a prefix
	// reserved for DNS infrastructure records.
	ExternalIPDNSReservedPrefix ExternalIPDNSReason = "ReservedDNSPrefix"
)

// ExternalIPDNSName is the derived publication name for one ExternalIP
// allocation. FQDN is non-empty only when Reason is empty, and
// ReservedPrefix is non-empty only when Reason is
// ExternalIPDNSReservedPrefix.
type ExternalIPDNSName struct {
	FQDN           string
	Reason         ExternalIPDNSReason
	ReservedPrefix string
}

// The managed publisher prefixes the typed ownership TXT record's first
// label with a 15-octet marker, leaving 48 of a DNS label's 63 octets for
// the ExternalIP name.
const externalIPDNSMaxNameLength = 48

// reservedDNSPrefixes are matched at the start of the stored name,
// longest first.
var reservedDNSPrefixes = []string{
	"external-dns-",
	"cname-",
	"aaaa-",
	"ns-",
	"a-",
}

var externalIPDNSLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// DeriveExternalIPDNSName composes the publication FQDN
// <externalIPName>.<projectToken>.<suffix> for an ExternalIP allocation.
// The stored name is checked in order: it must be a valid lowercase DNS
// label (ExternalIPDNSInvalidLabel), it must fit the publishable label
// limit (ExternalIPDNSLabelTooLong), and it must not start with one of the
// reserved publication prefixes "a-", "aaaa-", "cname-", "ns-" or
// "external-dns-" (ExternalIPDNSReservedPrefix, with the matched prefix).
// An eligible name is published verbatim. The project token and suffix are
// trusted inputs and are composed without validation.
func DeriveExternalIPDNSName(externalIPName, projectToken, suffix string) ExternalIPDNSName {
	if !externalIPDNSLabelRE.MatchString(externalIPName) {
		return ExternalIPDNSName{Reason: ExternalIPDNSInvalidLabel}
	}
	if len(externalIPName) > externalIPDNSMaxNameLength {
		return ExternalIPDNSName{Reason: ExternalIPDNSLabelTooLong}
	}
	for _, prefix := range reservedDNSPrefixes {
		if strings.HasPrefix(externalIPName, prefix) {
			return ExternalIPDNSName{Reason: ExternalIPDNSReservedPrefix, ReservedPrefix: prefix}
		}
	}
	return ExternalIPDNSName{FQDN: externalIPName + "." + projectToken + "." + suffix}
}
