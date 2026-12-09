/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package billing

import (
	"github.com/spf13/pflag"
)

// Names of the billing flags. LoadConfig reads each setting by its flag name.
const (
	FlagProvider                    = "billing-provider"
	FlagBaseURL                     = "billing-base-url"
	FlagCredentialFile              = "billing-credential-file"
	FlagCAFile                      = "billing-ca-file"
	FlagRetryCount                  = "billing-retry-count"
	FlagBreakerFailureThreshold     = "billing-pricing-breaker-failure-threshold"
	FlagBreakerFailureWindowSeconds = "billing-pricing-breaker-failure-window-seconds"
	FlagBreakerOpenSeconds          = "billing-pricing-breaker-open-seconds"
)

// AddFlags adds the billing flags to flags. Every flag is empty when unset, so the defaults stay in LoadConfig.
func AddFlags(flags *pflag.FlagSet) {
	_ = flags.String(FlagProvider, "", providerFlagHelp)
	_ = flags.String(FlagBaseURL, "", baseURLFlagHelp)
	_ = flags.String(FlagCredentialFile, "", credentialFileFlagHelp)
	_ = flags.String(FlagCAFile, "", caFileFlagHelp)
	_ = flags.String(FlagRetryCount, "", retryCountFlagHelp)
	_ = flags.String(FlagBreakerFailureThreshold, "", breakerFailureThresholdFlagHelp)
	_ = flags.String(FlagBreakerFailureWindowSeconds, "", breakerFailureWindowSecondsFlagHelp)
	_ = flags.String(FlagBreakerOpenSeconds, "", breakerOpenSecondsFlagHelp)
}

const providerFlagHelp = `
_KEY_ - Billing provider key, such as m360. Leave empty when no billing provider is configured.
`

const baseURLFlagHelp = `
_URL_ - Base URL of the billing provider API. HTTPS for any host, HTTP only for a loopback host. Required with a provider.
`

const credentialFileFlagHelp = `
_FILE_ - File holding the billing provider credential, usually a mounted Secret key. Required with a provider.
`

const caFileFlagHelp = `
_FILE_ - PEM file of extra roots trusted for the billing provider, on top of the system roots.
`

const retryCountFlagHelp = `
_COUNT_ - Retries after the first billing provider request. Zero or more. Defaults to 3.
`

const breakerFailureThresholdFlagHelp = `
_COUNT_ - Failed pricing requests that open the pricing breaker. One or more. Defaults to 5.
`

const breakerFailureWindowSecondsFlagHelp = `
_SECONDS_ - Window in which failed pricing requests are counted. One or more. Defaults to 30.
`

const breakerOpenSecondsFlagHelp = `
_SECONDS_ - How long the pricing breaker stays open before one probe request. One or more. Defaults to 30.
`
