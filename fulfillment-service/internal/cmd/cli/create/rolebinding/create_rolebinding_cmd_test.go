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
	"io"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
)

func TestRoleBindingFlagsMapToReferences(t *testing.T) {
	g := NewWithT(t)
	ctx := config.TenantIntoContext(t.Context(), "tenant-a")
	ctx = config.ProjectIntoContext(ctx, "team.apps")

	runner := runnerContext{
		name:              "team-members",
		role:              "tenant-reader",
		users:             []string{"alice", "bob"},
		userIDs:           []string{"user-id"},
		serviceAccountIDs: []string{"account-id-1", "account-id-2"},
	}
	binding := runner.binding(ctx)
	g.Expect(binding.GetMetadata().GetName()).To(Equal("team-members"))
	g.Expect(binding.GetMetadata().GetTenant()).To(Equal("tenant-a"))
	g.Expect(binding.GetMetadata().GetProject()).To(Equal("team.apps"))
	spec := binding.GetSpec()
	g.Expect(spec.GetRole().GetName()).To(Equal("tenant-reader"))
	g.Expect(spec.GetRole().GetId()).To(BeEmpty())
	g.Expect(spec.GetUsers()).To(HaveLen(3))
	g.Expect(spec.GetUsers()[0].GetName()).To(Equal("alice"))
	g.Expect(spec.GetUsers()[1].GetName()).To(Equal("bob"))
	g.Expect(spec.GetUsers()[2].GetId()).To(Equal("user-id"))
	g.Expect(spec.GetServiceAccounts()).To(HaveLen(2))
	g.Expect(spec.GetServiceAccounts()[0].GetId()).To(Equal("account-id-1"))
	g.Expect(spec.GetServiceAccounts()[1].GetId()).To(Equal("account-id-2"))
}

func TestCreateRequiresExactlyOneRoleSelector(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"missing role", nil, "[role role-id]"},
		{"both selectors", []string{"--role", "tenant-reader", "--role-id", "role-id"}, "[role role-id]"},
		{"empty selector", []string{"--role="}, "non-empty value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := NewWithT(t)
			cmd := Cmd()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append([]string{"--name", "readers"}, test.args...))
			g.Expect(cmd.Execute()).To(MatchError(ContainSubstring(test.want)))
		})
	}
}
