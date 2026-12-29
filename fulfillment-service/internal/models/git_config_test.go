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

package models

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
)

var _ = Describe("Models Git configuration", func() {
	Describe("newModelsGitWriterFromEnv", func() {
		It("returns an unconfigured writer when no repository is set", func(ctx SpecContext) {
			GinkgoT().Setenv("AI_GRID_GIT_URL", "")
			GinkgoT().Setenv("AI_GRID_GIT_TOKEN_FILE", "")

			writer, err := newModelsGitWriterFromEnv()
			Expect(err).ToNot(HaveOccurred())
			_, err = writer.Head(ctx)
			Expect(err).To(MatchError(gitops.ErrNotConfigured))
		})

		// missingTokenFile is replaced inside the spec with a path in a fresh temporary directory that does not exist.
		const missingTokenFile = "<missing>"

		DescribeTable("rejects invalid configuration",
			func(url, tokenFile, readAge, wantError string) {
				if tokenFile == missingTokenFile {
					tokenFile = filepath.Join(GinkgoT().TempDir(), "missing")
				}
				GinkgoT().Setenv("AI_GRID_GIT_URL", url)
				GinkgoT().Setenv("AI_GRID_GIT_TOKEN_FILE", tokenFile)
				GinkgoT().Setenv("AI_GRID_GIT_READ_MAX_AGE", readAge)

				_, err := newModelsGitWriterFromEnv()
				Expect(err).To(MatchError(ContainSubstring(wantError)))
			},
			Entry("token without repository", "", "token", "", "TOKEN_FILE is set but AI_GRID_GIT_URL is not"),
			Entry("credentials in URL", "https://user:secret@example.test/repo.git", "", "", "URL must be a URL without credentials"),
			Entry("malformed URL", "https://example.test/%zz", "", "", "URL must be a URL without credentials"),
			Entry("missing token file", "https://example.test/repo.git", missingTokenFile, "", "read AI_GRID_GIT_TOKEN_FILE"),
			Entry("invalid read age", "https://example.test/repo.git", "", "soon", "must be a non-negative duration"),
			Entry("negative read age", "https://example.test/repo.git", "", "-1s", "must be a non-negative duration"),
		)

		It("rejects a token over HTTP", func() {
			tokenFile := filepath.Join(GinkgoT().TempDir(), "token")
			Expect(os.WriteFile(tokenFile, []byte("secret"), 0o600)).To(Succeed())
			GinkgoT().Setenv("AI_GRID_GIT_URL", "http://example.test/repo.git")
			GinkgoT().Setenv("AI_GRID_GIT_TOKEN_FILE", tokenFile)
			GinkgoT().Setenv("AI_GRID_GIT_READ_MAX_AGE", "30s")

			_, err := newModelsGitWriterFromEnv()
			Expect(err).To(MatchError(ContainSubstring("token is sent only over https")))
		})
	})

	Describe("subscription namespace flag", func() {
		It("defaults to the default subscription namespace and accepts overrides", func() {
			var namespace string
			flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
			AddSubscriptionNamespaceFlag(flags, &namespace)
			Expect(flags.Parse(nil)).To(Succeed())
			Expect(namespace).To(Equal(DefaultSubscriptionNamespace))
			Expect(flags.Parse([]string{"--" + SubscriptionNamespaceFlagName, "custom-maas"})).To(Succeed())
			Expect(namespace).To(Equal("custom-maas"))
		})

		DescribeTable("validates the namespace",
			func(namespace string, valid bool) {
				err := ValidateSubscriptionNamespace(namespace)
				if valid {
					Expect(err).ToNot(HaveOccurred())
				} else {
					Expect(err).To(MatchError(ContainSubstring(SubscriptionNamespaceFlagName)))
				}
			},
			Entry("default", DefaultSubscriptionNamespace, true),
			Entry("custom", "custom-maas", true),
			Entry("empty", "", false),
			Entry("uppercase", "Custom", false),
			Entry("dot", "custom.maas", false),
		)
	})

	Describe("envOrDefault", func() {
		It("returns the fallback when unset and the value when configured", func() {
			GinkgoT().Setenv("AI_GRID_TEST_DEFAULT", "")
			Expect(envOrDefault("AI_GRID_TEST_DEFAULT", "fallback")).To(Equal("fallback"))
			GinkgoT().Setenv("AI_GRID_TEST_DEFAULT", "configured")
			Expect(envOrDefault("AI_GRID_TEST_DEFAULT", "fallback")).To(Equal("configured"))
		})
	})

	Describe("envBoolOrDefault", func() {
		DescribeTable("parses booleans and falls back on invalid values",
			func(value string, fallback, want bool) {
				GinkgoT().Setenv("AI_GRID_TEST_BOOL", value)
				Expect(envBoolOrDefault("AI_GRID_TEST_BOOL", fallback)).To(Equal(want))
			},
			Entry("padded true", " true ", false, true),
			Entry("zero", "0", true, false),
			Entry("typo", "typo", true, true),
		)
	})
})
