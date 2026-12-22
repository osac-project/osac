// Copyright 2026 Red Hat Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in
// compliance with the License. You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software distributed under the License is
// distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or
// implied. See the License for the specific language governing permissions and limitations under the
// License.

package stamper

import (
	"google.golang.org/protobuf/encoding/protowire"
)

type wireLabel struct {
	name  string
	value string
}

const metricNameLabel = "__name__"

func decodeLabel(b []byte) (wireLabel, error) {
	var label wireLabel
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return label, errMalformed("label tag")
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			value, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return label, errMalformed("label name")
			}
			label.name = string(value)
			b = b[m:]
		case num == 2 && typ == protowire.BytesType:
			value, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return label, errMalformed("label value")
			}
			label.value = string(value)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return label, errMalformed("label field")
			}
			b = b[m:]
		}
	}
	return label, nil
}

func encodeLabel(label wireLabel) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, label.name)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendString(b, label.value)
	return b
}

func errMalformed(what string) error {
	return &malformedError{what: what}
}

type malformedError struct{ what string }

func (e *malformedError) Error() string {
	return "malformed remote-write request: " + e.what
}
