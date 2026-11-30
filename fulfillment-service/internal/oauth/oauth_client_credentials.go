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

import (
	"fmt"

	"github.com/osac-project/osac/fulfillment-service/internal/credentialfile"
)

// ClientID is configured either inline or as a file.
type ClientID struct {
	Value string
	File  string
}

// Validate requires exactly one ID source without opening the file. The label
// names the setting in each caller, for example "keycloak client ID".
func (id ClientID) Validate(label string) error {
	switch {
	case id.Value != "" && id.File != "":
		return fmt.Errorf("inline %s and %s file are mutually exclusive", label, label)
	case id.Value == "" && id.File == "":
		return fmt.Errorf("%s is mandatory", label)
	default:
		return nil
	}
}

// Resolve reads the current identifier for a grant or a Vault role binding.
func (id ClientID) Resolve() (string, error) {
	if id.File == "" {
		return id.Value, nil
	}
	return credentialfile.Read(id.File, "client identifier")
}
