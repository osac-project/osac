/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// Output formats of the global --output flag.
const (
	outputText = "text"
	outputJSON = "json"
)

// Exit codes. They are part of the tool's interface: scripts and CI branch on them.
const (
	exitOK        = 0 // no blocking result
	exitBlocking  = 1 // at least one blocking result
	exitCannotRun = 2 // bad flags, no chart, no cluster access, or nothing to check
)

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit %d", e.code)
	}
	return e.err.Error()
}

func newRootCommand() *cobra.Command {
	var output, colors string
	var asJSON bool
	root := &cobra.Command{
		Use:   "osac-install",
		Short: "Check an environment against the OSAC install preflight catalog",
		Long: `Runs the osac chart's install preflight checks on demand, outside helm install and helm upgrade.

The checks come from the chart you point at, so they always match the version you are about to install. The tool
only reads from the cluster and never prints Secret values.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if asJSON {
				if cmd.Flags().Changed("output") && output != outputJSON {
					return fmt.Errorf("--json conflicts with --output %s", output)
				}
				output = outputJSON
			}
			if output != outputText && output != outputJSON {
				return fmt.Errorf("--output must be %s or %s", outputText, outputJSON)
			}
			if colors != colorAuto && colors != colorAlways && colors != colorNever {
				return fmt.Errorf("--color must be %s, %s or %s", colorAuto, colorAlways, colorNever)
			}
			return nil
		},
	}
	root.PersistentFlags().StringVarP(&output, "output", "o", outputText,
		"Output format: text or json. With json, results and errors are JSON documents")
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "Shorthand for --output json")
	root.PersistentFlags().StringVar(&colors, "color", colorAuto,
		"Colors in text output: auto (on a terminal, unless NO_COLOR is set), always or never")
	_ = root.RegisterFlagCompletionFunc("output", staticCompletion(outputText, outputJSON))
	_ = root.RegisterFlagCompletionFunc("color", staticCompletion(colorAuto, colorAlways, colorNever))
	root.AddCommand(newCheckCommand(), newVersionCommand())
	return root
}

// outputFormat returns the --output value the command line asked for. It is best effort: when flag parsing itself
// failed, the format is whatever was parsed before the failure, and text otherwise.
func outputFormat(root *cobra.Command) string {
	if j, err := root.PersistentFlags().GetBool("json"); err == nil && j {
		return outputJSON
	}
	if f, err := root.PersistentFlags().GetString("output"); err == nil && f == outputJSON {
		return outputJSON
	}
	return outputText
}

func colorMode(root *cobra.Command) string {
	m, _ := root.PersistentFlags().GetString("color")
	return m
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the osac-install version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if outputFormat(cmd.Root()) == outputJSON {
				return writeJSON(cmd.OutOrStdout(), struct {
					Version string `json:"version"`
				}{version})
			}
			st := newStyle(colorMode(cmd.Root()), cmd.OutOrStdout())
			fmt.Fprintln(cmd.OutOrStdout(), st.paint(cyan, version))
			return nil
		},
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// reportError prints the failure of a command to w, as a JSON document when the command line asked for json, and
// returns the process exit code.
func reportError(w io.Writer, format string, st style, err error) int {
	code := exitCannotRun
	var exit *exitError
	if errors.As(err, &exit) {
		code = exit.code
		err = exit.err
	}
	switch {
	case err == nil: // a blocking result: the report on stdout already says everything
	case format == outputJSON:
		_ = writeJSON(w, struct {
			Error    string `json:"error"`
			ExitCode int    `json:"exitCode"`
		}{err.Error(), code})
	default:
		fmt.Fprintln(w, st.paint(boldRed, "Error:"), err)
	}
	return code
}
