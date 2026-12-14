/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package priceestimate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"gopkg.in/yaml.v3"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const (
	formatTable = "table"
	formatJSON  = "json"
	formatYAML  = "yaml"
)

// Cmd creates the command that estimates a selected configuration.
func Cmd() *cobra.Command {
	runner := &runnerContext{format: formatTable}
	result := &cobra.Command{
		Use:                   "priceestimate [FLAG...]",
		Aliases:               []string{string(proto.MessageName((*publicv1.PriceEstimate)(nil)))},
		Short:                 shortHelp,
		Long:                  longHelp,
		Example:               example,
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	flags := result.Flags()
	flags.StringVarP(
		&runner.filename,
		"filename",
		"f",
		"",
		filenameFlagHelp,
	)
	flags.StringVarP(
		&runner.format,
		"output",
		"o",
		formatTable,
		outputFlagHelp,
	)
	return result
}

type runnerContext struct {
	filename string
	format   string
}

func (c *runnerContext) run(command *cobra.Command, _ []string) error {
	ctx := command.Context()
	if c.format != formatTable && c.format != formatJSON && c.format != formatYAML {
		return fmt.Errorf("unknown output format %q, choose table, json or yaml", c.format)
	}
	if c.filename == "" {
		return fmt.Errorf("an estimate request file is required with --filename or -f")
	}
	settings := config.SettingsFromContext(ctx)
	if !settings.Armed() {
		return fmt.Errorf("there is no configuration, run the 'login' command")
	}
	conn, err := settings.Connect(ctx, command.Flags())
	if err != nil {
		return fmt.Errorf("failed to create gRPC connection: %w", err)
	}
	defer conn.Close()

	request, err := readRequest(command, c.filename)
	if err != nil {
		return err
	}
	response, err := publicv1.NewPriceEstimatesClient(conn).Create(ctx, request)
	if err != nil {
		return fmt.Errorf("failed to estimate configuration: %w", err)
	}
	if !response.HasObject() {
		return fmt.Errorf("no estimate was returned")
	}
	return render(ctx, terminal.ConsoleFromContext(ctx), c.format, response.GetObject())
}

func readRequest(command *cobra.Command, filename string) (*publicv1.PriceEstimatesCreateRequest, error) {
	input := command.InOrStdin()
	if filename != "-" {
		// #nosec G304 -- this local CLI reads the request file selected by its user.
		file, err := os.Open(filename)
		if err != nil {
			return nil, fmt.Errorf("failed to open estimate request file: %w", err)
		}
		defer file.Close()
		input = file
	}
	data, err := io.ReadAll(input)
	if err != nil {
		return nil, fmt.Errorf("failed to read estimate request: %w", err)
	}
	var value any
	if err := yaml.Unmarshal(data, &value); err != nil {
		return nil, fmt.Errorf("failed to parse estimate request: %w", err)
	}
	jsonData, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("failed to convert estimate request to JSON: %w", err)
	}
	request := &publicv1.PriceEstimatesCreateRequest{}
	if err := protojson.Unmarshal(jsonData, request); err != nil {
		return nil, fmt.Errorf("failed to decode estimate request: %w", err)
	}
	if !request.HasConfiguration() {
		return nil, fmt.Errorf("estimate request configuration is required")
	}
	return request, nil
}

func render(ctx context.Context, console *terminal.Console, format string, estimate *publicv1.PriceEstimate) error {
	if estimate == nil {
		return fmt.Errorf("estimate is required")
	}
	switch format {
	case formatTable:
		return renderTable(console, estimate)
	case formatJSON, formatYAML:
		message, err := anypb.New(estimate)
		if err != nil {
			return fmt.Errorf("failed to encode estimate: %w", err)
		}
		data, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(message)
		if err != nil {
			return fmt.Errorf("failed to encode estimate: %w", err)
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return fmt.Errorf("failed to encode estimate: %w", err)
		}
		if format == formatJSON {
			console.RenderJson(ctx, value)
		} else {
			console.RenderYaml(ctx, value)
		}
		return nil
	default:
		return fmt.Errorf("unknown output format %q, choose table, json or yaml", format)
	}
}

func renderTable(console *terminal.Console, estimate *publicv1.PriceEstimate) error {
	writer := tabwriter.NewWriter(console, 0, 0, 2, ' ', 0)
	fmt.Fprintf(writer, "CURRENCY\t%s\n", terminal.SanitizeTerminalText(estimate.GetCurrencyCode()))
	fmt.Fprintln(writer, "SERVICE\tCOMPONENT\tRATE\tUNIT\tHOURLY\tMONTHLY")
	for _, component := range estimate.GetComponents() {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\n",
			terminal.SanitizeTerminalText(component.GetService()), terminal.SanitizeTerminalText(component.GetDescription()),
			terminal.SanitizeTerminalText(component.GetRateAmount()), terminal.SanitizeTerminalText(component.GetRateUnit()),
			terminal.SanitizeTerminalText(component.GetHourlyAmount()), terminal.SanitizeTerminalText(component.GetMonthlyAmount()))
	}
	fmt.Fprintf(writer, "TOTAL\t-\t-\t-\t%s\t%s\n",
		terminal.SanitizeTerminalText(estimate.GetHourlyAmount()), terminal.SanitizeTerminalText(estimate.GetMonthlyAmount()))
	return writer.Flush()
}

const shortHelp = `Estimate a selected VMaaS or CaaS configuration`

const longHelp = `Request a fresh prospective price estimate for one selected configuration.
The output is an estimate, not a provider quote or charge. Monthly values use OSAC's fixed 730-hour month.`

const example = `  # Estimate a selected configuration from a JSON or YAML request
  osac create priceestimate -f estimate.yaml

  # Render machine-readable JSON
  osac create priceestimate -f estimate.yaml -o json`

const filenameFlagHelp = `_FILE_ - JSON or YAML PriceEstimates.Create request. Use {{ bt }}-{{ bt }} to read from stdin.`
const outputFlagHelp = `_FORMAT_ - Output format: {{ bt }}table{{ bt }}, {{ bt }}json{{ bt }} or {{ bt }}yaml{{ bt }}.`
