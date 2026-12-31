/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package storagebackend

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/terminal"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type storageBackendsServer struct {
	privatev1.UnimplementedStorageBackendsServer
	request *privatev1.StorageBackendsCreateRequest
}

func (s *storageBackendsServer) Create(_ context.Context, request *privatev1.StorageBackendsCreateRequest) (*privatev1.StorageBackendsCreateResponse, error) {
	s.request = request
	return privatev1.StorageBackendsCreateResponse_builder{Object: request.GetObject()}.Build(), nil
}

var _ = Describe("Create storage backend", func() {
	DescribeTable("sends the requested provider and applicable credentials",
		func(provider string, flags []string, expectedError string, credentials bool) {
			server := testing.NewServer()
			DeferCleanup(server.Stop)
			backends := &storageBackendsServer{}
			privatev1.RegisterStorageBackendsServer(server.Registrar(), backends)
			server.Start()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			settings, err := config.NewSettings().SetLogger(logger).SetDir(GinkgoT().TempDir()).Build()
			Expect(err).NotTo(HaveOccurred())
			settings.SetAddress(server.Address())
			settings.SetPlaintext(true)
			console, err := terminal.NewConsole().SetLogger(logger).SetStdout(io.Discard).SetStderr(io.Discard).Build()
			Expect(err).NotTo(HaveOccurred())
			ctx := logging.LoggerIntoContext(context.Background(), logger)
			ctx = config.SettingsIntoContext(ctx, settings)
			ctx = terminal.ConsoleIntoContext(ctx, console)
			cmd := Cmd()
			cmd.SetContext(ctx)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			args := append([]string{"--name", "customer-storage", "--provider", provider}, flags...)
			var password string
			if len(flags) > 0 && flags[len(flags)-1] == "--password" {
				password = rand.Text()
				args = append(args, password)
			}
			cmd.SetArgs(args)
			err = cmd.Execute()
			if expectedError != "" {
				Expect(err).To(MatchError(ContainSubstring(expectedError)))
				Expect(backends.request).To(BeNil())
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(backends.request).NotTo(BeNil())
			spec := backends.request.GetObject().GetSpec()
			Expect(spec.GetProvider()).To(Equal(provider))
			if credentials {
				Expect(spec.GetCredentials().GetUsername()).To(Equal("admin"))
				Expect(spec.GetCredentials().GetPassword()).To(Equal(password))
			} else {
				Expect(spec.GetCredentials()).To(BeNil())
			}
		},
		Entry("CSP-managed without connection details", "csp-managed", nil, "", false),
		Entry("CSP-managed with endpoint", "csp-managed", []string{"--endpoint", "https://storage.example.com"}, "do not accept an endpoint or credentials", false),
		Entry("CSP-managed with credentials", "csp-managed", []string{"--username", "admin"}, "do not accept an endpoint or credentials", false),
		Entry("removed ownership flag", "csp-managed", []string{"--csp-managed"}, "unknown flag", false),
		Entry("OSAC-managed NetApp", "netapp", nil, "use provider 'csp-managed'", false),
		Entry("Pure requires endpoint", "pure", nil, "endpoint is required", false),
		Entry("Pure requires password", "pure", []string{"--endpoint", "https://storage.example.com", "--username", "admin"}, "password is required", false),
		Entry("Pure sends valid credentials", "pure", []string{"--endpoint", "https://storage.example.com", "--username", "admin", "--password"}, "", true),
		Entry("VAST endpoint only", "vast", []string{"--endpoint", "https://storage.example.com"}, "", false),
		Entry("VAST still requires endpoint", "vast", []string{}, "endpoint is required", false),
		Entry("VAST explicitly empty login", "vast", []string{"--endpoint", "https://storage.example.com", "--username=", "--password="}, "username is required", false),
		Entry("VAST explicitly empty password alone", "vast", []string{"--endpoint", "https://storage.example.com", "--password="}, "username is required", false),
		Entry("VAST supplied username requires password", "vast", []string{"--endpoint", "https://storage.example.com", "--username", "admin"}, "password is required", false),
		Entry("VAST supplied password requires username", "vast", []string{"--endpoint", "https://storage.example.com", "--password"}, "username is required", false),
		Entry("VAST can send backend credentials", "vast", []string{"--endpoint", "https://storage.example.com", "--username", "admin", "--password"}, "", true),
		Entry("Pure still requires credentials", "pure", []string{"--endpoint", "https://storage.example.com"}, "username is required", false),
	)
})
