/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// Package statusdisplay renders the singleton status objects returned by the get subcommands, so that every status
// command prints its table, JSON and YAML in the same way.
package statusdisplay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"unicode"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
)

// Output formats accepted by the status commands.
const (
	FormatTable = "table"
	FormatJson  = "json"
	FormatYaml  = "yaml"
)

// ValidateFormat rejects an output format that the status commands can't render.
func ValidateFormat(format string) error {
	switch format {
	case FormatTable, FormatJson, FormatYaml:
		return nil
	}
	return fmt.Errorf("unknown output format '%s', should be '%s', '%s' or '%s'",
		format, FormatTable, FormatJson, FormatYaml)
}

// Enum is the shape shared by the API enumerations that the status commands display.
type Enum interface {
	~int32
	String() string
}

// EnumLabel renders an enumeration value without its API prefix, and a dash for the unset value.
func EnumLabel[E Enum](value E, prefix string) string {
	if int32(value) == 0 {
		return "-"
	}
	if label, ok := strings.CutPrefix(value.String(), prefix); ok {
		return label
	}
	return fmt.Sprintf("UNKNOWN:%d", value)
}

// OrDash replaces an empty value with a dash and replaces terminal control characters, so that provider-supplied text
// can't rewrite the table.
func OrDash(value string) string {
	if value == "" {
		return "-"
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
}

// WriteTable writes one aligned row under its header. A status is a single object, so a table is always one header and
// one row.
func WriteTable(writer io.Writer, header, values []string) error {
	table := tabwriter.NewWriter(writer, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, strings.Join(header, "\t")); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(table, strings.Join(values, "\t")); err != nil {
		return err
	}
	return table.Flush()
}

// EncodeObject converts a message into the generic value that the JSON and YAML renderers print: the message wrapped
// in a protobuf Any envelope and decoded with the API field names.
func EncodeObject(options protojson.MarshalOptions, object proto.Message) (any, error) {
	wrapper, err := anypb.New(object)
	if err != nil {
		return nil, err
	}
	data, err := options.Marshal(wrapper)
	if err != nil {
		return nil, err
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// RenderStructured writes the status as JSON or YAML with the API field names.
func RenderStructured(ctx context.Context, console *terminal.Console, format string, status proto.Message) error {
	var render func(context.Context, any)
	switch format {
	case FormatJson:
		render = console.RenderJson
	case FormatYaml:
		render = console.RenderYaml
	default:
		return fmt.Errorf("output format '%s' has no structured encoding", format)
	}
	value, err := EncodeObject(protojson.MarshalOptions{UseProtoNames: true}, status)
	if err != nil {
		return fmt.Errorf("failed to encode status: %w", err)
	}
	render(ctx, value)
	return nil
}
