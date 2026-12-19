/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package billing

import "strings"

// CurrencyCode returns code in uppercase when it is exactly three ASCII letters, and "" otherwise. It is the single
// rule for a provider-supplied currency code: adapters normalize what the provider sends with it, and callers
// validate stored values with it, so no component invents, abbreviates or accepts a code of another shape. A
// provider that sends a currency name such as "United States Dollar" therefore yields "" rather than a guess.
func CurrencyCode(code string) string {
	if len(code) != 3 {
		return ""
	}
	for _, r := range code {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return ""
		}
	}
	return strings.ToUpper(code)
}
