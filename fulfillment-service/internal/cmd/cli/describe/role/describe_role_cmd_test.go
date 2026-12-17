/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package role

import (
	"errors"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func TestRenderRoleSanitizesText(t *testing.T) {
	g := NewWithT(t)
	role := publicv1.Role_builder{
		Spec: publicv1.RoleSpec_builder{
			Title:       "VM\x1b[2J Reader",
			Description: "First line\nSecond\u202e line",
		}.Build(),
		Status: publicv1.RoleStatus_builder{Message: new("Status\nmessage")}.Build(),
	}.Build()
	var output strings.Builder
	g.Expect(renderRole(&output, role)).To(Succeed())
	g.Expect(output.String()).To(And(
		MatchRegexp(`(?m)^Title: +VM \[2J Reader$`),
		MatchRegexp(`(?m)^Message: +Status message$`),
		ContainSubstring("First line\nSecond  line\n"),
		ContainSubstring("\nPermissions:\n  (none)\n"),
	))
}

func TestRenderRoleStopsOnWriteError(t *testing.T) {
	g := NewWithT(t)
	writeErr := errors.New("write failed")
	output := &failOnceWriter{err: writeErr}

	g.Expect(renderRole(output, publicv1.Role_builder{}.Build())).To(MatchError(writeErr))
	g.Expect(output.writes).To(Equal(1))
}

type failOnceWriter struct {
	err    error
	writes int
}

func (w *failOnceWriter) Write(data []byte) (int, error) {
	w.writes++
	if w.writes == 1 {
		return 0, w.err
	}
	return len(data), nil
}
