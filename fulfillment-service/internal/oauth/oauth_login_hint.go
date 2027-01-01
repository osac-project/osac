/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package oauth

import "net/mail"

// ParseEmailLoginHint returns the user value when it is a simple e-mail
// address. An empty result means the value should not be sent as a login hint.
func ParseEmailLoginHint(user string) string {
	address, err := mail.ParseAddress(user)
	if err != nil || address.Address != user {
		return ""
	}
	return user
}
