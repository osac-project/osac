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
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/osac-project/osac/osac-installer/pkg/check"
)

// Values of the global --color flag.
const (
	colorAuto   = "auto"
	colorAlways = "always"
	colorNever  = "never"
)

// style wraps text in ANSI escapes when enabled and returns it untouched otherwise, so the plain output of pipes,
// files and CI logs never carries escape codes.
type style struct{ enabled bool }

const (
	reset     = "\x1b[0m"
	bold      = "1"
	dim       = "2"
	red       = "31"
	green     = "32"
	yellow    = "33"
	magenta   = "35"
	cyan      = "36"
	boldRed   = "1;31"
	boldGreen = "1;32"
)

func (s style) paint(code, text string) string {
	if !s.enabled || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + reset
}

// newStyle decides whether w gets colors. An explicit --color always or never wins. In auto mode colors need a
// terminal, no NO_COLOR in the environment (https://no-color.org) and a TERM that is not dumb.
func newStyle(mode string, w io.Writer) style {
	switch mode {
	case colorAlways:
		return style{true}
	case colorNever:
		return style{false}
	}
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return style{false}
	}
	f, ok := w.(*os.File)
	return style{ok && term.IsTerminal(int(f.Fd()))}
}

// badge is the status label of a result line. The label word is always present; the symbol only joins it when
// styled, so plain output stays greppable and ASCII.
func (s style) badge(status string) string {
	label := fmt.Sprintf("%-7s", strings.ToUpper(status))
	if !s.enabled {
		return label
	}
	switch status {
	case check.StatusPass:
		return s.paint(boldGreen, "✓ "+label)
	case check.StatusFail:
		return s.paint(boldRed, "✗ "+label)
	case check.StatusWarn:
		return s.paint("1;33", "! "+label)
	default:
		return s.paint("1;35", "? "+label)
	}
}

func (s style) verdict(v string) string {
	switch v {
	case check.VerdictReady:
		return s.paint(boldGreen, v)
	case check.VerdictDegraded:
		return s.paint("1;33", v)
	default:
		return s.paint(boldRed, v)
	}
}

// count colors a summary number only when it is not zero, so the eye lands on what needs attention.
func (s style) count(n int, code, label string) string {
	text := fmt.Sprintf("%d %s", n, label)
	if n == 0 {
		return s.paint(dim, text)
	}
	return s.paint(code, text)
}
