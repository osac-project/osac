/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package cani_test

import (
	"context"
	"io"
	"log/slog"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	"github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli"
	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	testutils "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type reviewServer struct {
	publicv1.UnimplementedSelfSubjectAccessReviewsServer
	tenant string
}

func (s *reviewServer) Create(
	_ context.Context, request *publicv1.SelfSubjectAccessReviewsCreateRequest,
) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error) {
	s.tenant = request.GetObject().GetMetadata().GetTenant()
	return publicv1.SelfSubjectAccessReviewsCreateResponse_builder{
		Object: publicv1.SelfSubjectAccessReview_builder{
			Status: publicv1.SelfSubjectAccessReviewStatus_builder{Allowed: true}.Build(),
		}.Build(),
	}.Build(), nil
}

var _ = Describe("can-i effective tenant", func() {
	table.DescribeTable("uses the effective tenant",
		func(args []string, savedTenant, expected string) {
			GinkgoT().Setenv("HOME", GinkgoT().TempDir())

			By("starting a server that records the access-review tenant")
			server := testutils.NewServer()
			reviews := &reviewServer{}
			publicv1.RegisterSelfSubjectAccessReviewsServer(server.Registrar(), reviews)
			server.Start()
			DeferCleanup(server.Stop)

			By("saving CLI settings with the requested tenant")
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			configDir := GinkgoT().TempDir()
			settings, err := config.NewSettings().
				SetLogger(logger).
				SetDir(configDir).
				Build()
			Expect(err).NotTo(HaveOccurred())
			settings.SetAddress(server.Address())
			settings.SetPlaintext(true)
			settings.SetTenant(savedTenant)
			ctx := logging.LoggerIntoContext(context.Background(), logger)
			Expect(settings.Save(ctx)).To(Succeed())

			By("running can-i with the effective tenant")
			root, err := cli.Root()
			Expect(err).NotTo(HaveOccurred())
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			cliArgs := []string{"--config", configDir, "--cache", GinkgoT().TempDir()}
			cliArgs = append(cliArgs, args...)
			cliArgs = append(cliArgs, "can-i", "list", "clusters")
			root.SetArgs(cliArgs)
			Expect(root.ExecuteContext(ctx)).To(Succeed())

			Expect(reviews.tenant).To(Equal(expected))
		},
		table.Entry("inline flag overrides saved tenant",
			[]string{"--tenant", "tenant-command-line"},
			"tenant-settings",
			"tenant-command-line"),
		table.Entry("omitted flag uses saved tenant",
			nil,
			"tenant-settings",
			"tenant-settings"),
		table.Entry("no tenant leaves the review unscoped",
			nil,
			"",
			""),
	)
})
