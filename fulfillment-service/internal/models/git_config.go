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
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
)

const defaultModelsGitReadMaxAge = 10 * time.Second

// ModelsGitProjectionEnabled reports whether the Git catalog is configured.
// The API admission paths and controller startup must use the same gate.
func ModelsGitProjectionEnabled() bool {
	return os.Getenv("AI_GRID_GIT_URL") != ""
}

func newModelsGitWriterFromEnv() (gitops.Writer, error) {
	if err := ValidateModelBooleanEnv(); err != nil {
		return nil, err
	}
	config := gitops.RepoConfig{
		URL:         os.Getenv("AI_GRID_GIT_URL"),
		Branch:      envOrDefault("AI_GRID_GIT_BRANCH", "main"),
		AuthorName:  "osac-fulfillment-service",
		AuthorEmail: "osac-fulfillment-service@noreply.invalid",
	}
	tokenFile := os.Getenv("AI_GRID_GIT_TOKEN_FILE")
	if config.URL == "" {
		if tokenFile != "" {
			return nil, errors.New("AI_GRID_GIT_TOKEN_FILE is set but AI_GRID_GIT_URL is not")
		}
		return gitops.Unconfigured{}, nil
	}
	u, err := url.Parse(config.URL)
	if err != nil || u.User != nil {
		return nil, errors.New("AI_GRID_GIT_URL must be a URL without credentials")
	}
	if tokenFile != "" {
		token, err := os.ReadFile(tokenFile) // #nosec G304 G703 -- path is trusted deployment configuration
		if err != nil {
			return nil, fmt.Errorf("read AI_GRID_GIT_TOKEN_FILE: %w", err)
		}
		config.Token = strings.TrimSpace(string(token))
	}
	readMaxAge := os.Getenv("AI_GRID_GIT_READ_MAX_AGE")
	if readMaxAge != "" {
		config.ReadMaxAge, err = time.ParseDuration(readMaxAge)
		if err != nil || config.ReadMaxAge < 0 {
			return nil, fmt.Errorf("AI_GRID_GIT_READ_MAX_AGE %q must be a non-negative duration", readMaxAge)
		}
	} else {
		config.ReadMaxAge = defaultModelsGitReadMaxAge
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return gitops.StartBackgroundWriter(context.Background(), func(ctx context.Context) (gitops.Writer, error) {
		return gitops.NewRepoWriter(ctx, config)
	}, time.Second), nil
}

// ValidateModelBooleanEnv checks the configured Models integration booleans.
func ValidateModelBooleanEnv() error {
	for _, name := range []string{"AI_GRID_SPOKE_SPEC_FALLBACK", "AI_GRID_CATALOG_OWNERSHIP_SOFT_FAIL"} {
		value, exists := os.LookupEnv(name)
		if !exists || value == "" {
			continue
		}
		if _, err := strconv.ParseBool(strings.TrimSpace(value)); err != nil {
			return fmt.Errorf("%s must be a boolean: %w", name, err)
		}
	}
	return nil
}

// NewModelsGitWriterFromEnv builds the background Git writer used by the
// fulfillment controller to project model state into the AI Grid catalog.
func NewModelsGitWriterFromEnv() (gitops.Writer, error) {
	return newModelsGitWriterFromEnv()
}

// SubscriptionNamespaceFlagName is the name of the flag that sets the
// namespace of the objects that the AI Grid catalog projects for models and
// subscriptions. The gRPC server and the controller must use the same value.
const SubscriptionNamespaceFlagName = "ai-grid-subscription-namespace"

// AddSubscriptionNamespaceFlag adds the subscription namespace flag to flags,
// storing its value in target.
func AddSubscriptionNamespaceFlag(flags *pflag.FlagSet, target *string) {
	flags.StringVar(
		target,
		SubscriptionNamespaceFlagName,
		DefaultSubscriptionNamespace,
		"Namespace of the objects that the AI Grid catalog projects for models and subscriptions. "+
			"The gRPC server and the controller must use the same value.",
	)
}

// ValidateSubscriptionNamespace checks that namespace is a valid Kubernetes
// namespace name.
func ValidateSubscriptionNamespace(namespace string) error {
	if problems := validation.IsDNS1123Label(namespace); len(problems) > 0 {
		return fmt.Errorf(
			"flag --%s value %q is not a valid namespace: %s",
			SubscriptionNamespaceFlagName, namespace, strings.Join(problems, "; "),
		)
	}
	return nil
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// envBoolOrDefault reads a boolean setting from name, falling back when unset.
// Recognized true values: 1, t, T, true, TRUE, True; false values: 0, f, F,
// false, FALSE, False (strconv.ParseBool semantics). Service startup validates
// configured values with ValidateModelBooleanEnv before using this fallback.
func envBoolOrDefault(name string, fallback bool) bool {
	if value, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(name))); err == nil {
		return value
	}
	return fallback
}
