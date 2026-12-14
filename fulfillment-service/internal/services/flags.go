/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package services

import (
	"fmt"

	"github.com/spf13/pflag"
)

// serviceFlagNames contains the names of the command-line flags that control
// service tier enablement. Keep in sync with the service tier flags in RegisterFlags.
var serviceFlagNames = []string{
	"enable-caas",
	"enable-vmaas",
	"enable-bmaas",
	"enable-maas",
}

type Flags struct {
	CaaS  bool
	VMaaS bool
	BMaaS bool
	MaaS  bool

	// Quota enables quota enforcement. It is a feature flag, not a service tier.
	Quota bool
}

func RegisterFlags(flags *pflag.FlagSet) *Flags {
	f := &Flags{}
	flags.BoolVar(&f.CaaS, "enable-caas", false,
		"Enable the CaaS (Container as a Service) endpoints.")
	flags.BoolVar(&f.VMaaS, "enable-vmaas", false,
		"Enable the VMaaS (Virtual Machine as a Service) endpoints.")
	flags.BoolVar(&f.BMaaS, "enable-bmaas", false,
		"Enable the BMaaS (Bare Metal as a Service) endpoints.")
	flags.BoolVar(&f.MaaS, "enable-maas", false,
		"Enable the MaaS (Metal as a Service) endpoints.")
	flags.BoolVar(&f.Quota, "enable-quota", false,
		"Enable quota enforcement.")
	return f
}

// EnableAllIfNoneSet enables all services when no enable flag was supplied.
// When flags is non-nil and any enable flag was explicitly provided, the
// explicit values are preserved as given, including all-false configurations.
// A nil flag set keeps the legacy behavior of enabling all services when every
// field is false, for callers that build Flags programmatically.
func (f *Flags) EnableAllIfNoneSet(flags *pflag.FlagSet) {
	if flags != nil {
		for _, name := range serviceFlagNames {
			if flags.Changed(name) {
				return
			}
		}
	}
	if !f.CaaS && !f.VMaaS && !f.BMaaS && !f.MaaS {
		f.CaaS = true
		f.VMaaS = true
		f.BMaaS = true
		f.MaaS = true
	}
}

func (f *Flags) Validate() error {
	if !f.CaaS && !f.VMaaS && !f.BMaaS && !f.MaaS {
		return fmt.Errorf(
			"at least one of CaaS, VMaaS, BMaaS, or MaaS must be enabled")
	}
	if f.CaaS && !f.VMaaS && !f.BMaaS {
		return fmt.Errorf("CaaS requires at least one of VMaaS or BMaaS")
	}
	return nil
}

func (f *Flags) EnabledServices() []string {
	var result []string
	if f.CaaS {
		result = append(result, "caas")
	}
	if f.VMaaS {
		result = append(result, "vmaas")
	}
	if f.BMaaS {
		result = append(result, "bmaas")
	}
	if f.MaaS {
		result = append(result, "maas")
	}
	if result == nil {
		return []string{}
	}
	return result
}
