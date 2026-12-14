/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package output holds the output formats and the encoding shared by the CLI commands that print a response.
package output

import (
	"encoding/json"
	"fmt"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Supported output formats.
const (
	Table = "table"
	JSON  = "json"
	YAML  = "yaml"
)

// FormatFlagHelp is the standard help of a command's output flag.
const FormatFlagHelp = `_FORMAT_ - Output format. Must be one of {{ bt }}table{{ bt }}, {{ bt }}json{{ bt }} or {{ bt }}yaml{{ bt }}.`

// Validate returns an error when the format is not one of the supported output formats.
func Validate(format string) error {
	switch format {
	case Table, JSON, YAML:
		return nil
	default:
		return fmt.Errorf("unknown output format '%s', should be '%s', '%s' or '%s'", format, Table, JSON, YAML)
	}
}

// Encode converts a protobuf message to the generic value the console renders as JSON or YAML, with proto field
// names.
func Encode(message proto.Message) (map[string]any, error) {
	data, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(message)
	if err != nil {
		return nil, err
	}
	value := map[string]any{}
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	return value, nil
}
