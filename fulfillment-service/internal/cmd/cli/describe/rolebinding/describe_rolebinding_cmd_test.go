/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package rolebinding

import (
	"bytes"
	"errors"
	"testing"

	. "github.com/onsi/gomega"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func TestRenderRoleBinding(t *testing.T) {
	g := NewWithT(t)
	binding := publicv1.RoleBinding_builder{
		Id:       "binding-id",
		Metadata: publicv1.Metadata_builder{Name: "readers", Tenant: "tenant-a", Project: "apps"}.Build(),
		Spec: publicv1.RoleBindingSpec_builder{
			Role: publicv1.RoleReference_builder{Name: "tenant-reader", Id: "role-id"}.Build(),
			Users: []*publicv1.UserReference{
				publicv1.UserReference_builder{Name: "alice", Id: "user-id"}.Build(),
				publicv1.UserReference_builder{Name: "bob"}.Build(),
			},
			ServiceAccounts: []*publicv1.ServiceAccountReference{
				publicv1.ServiceAccountReference_builder{Id: "account-id", Name: "worker\x1b[2J"}.Build(),
				publicv1.ServiceAccountReference_builder{Id: "id-only-account"}.Build(),
			},
		}.Build(),
		Status: publicv1.RoleBindingStatus_builder{
			State:   publicv1.RoleBindingState_ROLE_BINDING_STATE_FAILED,
			Message: new("Binding could not be applied\nTry again"),
		}.Build(),
	}.Build()
	var output bytes.Buffer
	g.Expect(renderBinding(&output, binding)).To(Succeed())
	g.Expect(output.String()).To(And(
		MatchRegexp(`(?m)^Tenant: +tenant-a$`),
		MatchRegexp(`(?m)^Project: +apps$`),
		MatchRegexp(`(?m)^Role: +tenant-reader$`),
		MatchRegexp(`(?m)^Users: +alice, bob$`),
		MatchRegexp(`(?m)^Service accounts: +worker \[2J, id-only-account$`),
		MatchRegexp(`(?m)^State: +FAILED$`),
		MatchRegexp(`(?m)^Message: +Binding could not be applied Try again$`),
	))
}

func TestRenderRoleBindingReturnsFlushError(t *testing.T) {
	g := NewWithT(t)
	writeErr := errors.New("write failed")
	binding := publicv1.RoleBinding_builder{}.Build()

	g.Expect(renderBinding(failingWriter{err: writeErr}, binding)).To(MatchError(writeErr))
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) {
	return 0, w.err
}
