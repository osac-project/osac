package servers

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/gitops"
)

func setModelsGitURLForSpec(value string) {
	previous, existed := os.LookupEnv("AI_GRID_GIT_URL")
	gomega.Expect(os.Setenv("AI_GRID_GIT_URL", value)).To(gomega.Succeed())
	ginkgo.DeferCleanup(func() error {
		if existed {
			return os.Setenv("AI_GRID_GIT_URL", previous)
		}
		return os.Unsetenv("AI_GRID_GIT_URL")
	})
}

func TestNewModelsGitWriterFromEnvUnconfigured(t *testing.T) {
	t.Setenv("AI_GRID_GIT_URL", "")
	t.Setenv("AI_GRID_GIT_TOKEN_FILE", "")

	writer, err := newModelsGitWriterFromEnv()
	if err != nil {
		t.Fatalf("newModelsGitWriterFromEnv: %v", err)
	}
	if _, err := writer.Head(t.Context()); !errors.Is(err, gitops.ErrNotConfigured) {
		t.Fatalf("Head() error = %v, want ErrNotConfigured", err)
	}
}

func TestNewModelsGitWriterFromEnvRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name      string
		url       string
		tokenFile string
		readAge   string
		wantError string
	}{
		{name: "token without repository", tokenFile: "token", wantError: "TOKEN_FILE is set but AI_GRID_GIT_URL is not"},
		{name: "credentials in URL", url: "https://user:secret@example.test/repo.git", wantError: "URL must be a URL without credentials"},
		{name: "malformed URL", url: "https://example.test/%zz", wantError: "URL must be a URL without credentials"},
		{name: "missing token file", url: "https://example.test/repo.git", tokenFile: filepath.Join(t.TempDir(), "missing"), wantError: "read AI_GRID_GIT_TOKEN_FILE"},
		{name: "invalid read age", url: "https://example.test/repo.git", readAge: "soon", wantError: "must be a non-negative duration"},
		{name: "negative read age", url: "https://example.test/repo.git", readAge: "-1s", wantError: "must be a non-negative duration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AI_GRID_GIT_URL", tt.url)
			t.Setenv("AI_GRID_GIT_TOKEN_FILE", tt.tokenFile)
			t.Setenv("AI_GRID_GIT_READ_MAX_AGE", tt.readAge)

			_, err := newModelsGitWriterFromEnv()
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("newModelsGitWriterFromEnv() error = %v, want substring %q", err, tt.wantError)
			}
		})
	}

	t.Run("token over HTTP", func(t *testing.T) {
		tokenFile := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(tokenFile, []byte("secret"), 0o600); err != nil {
			t.Fatalf("write token file: %v", err)
		}
		t.Setenv("AI_GRID_GIT_URL", "http://example.test/repo.git")
		t.Setenv("AI_GRID_GIT_TOKEN_FILE", tokenFile)
		t.Setenv("AI_GRID_GIT_READ_MAX_AGE", "30s")

		_, err := newModelsGitWriterFromEnv()
		if err == nil || !strings.Contains(err.Error(), "token is sent only over https") {
			t.Fatalf("newModelsGitWriterFromEnv() error = %v, want token HTTPS error", err)
		}
	})
}

func TestEnvironmentDefaultsAndBooleanParsing(t *testing.T) {
	t.Setenv("AI_GRID_TEST_DEFAULT", "")
	if got := envOrDefault("AI_GRID_TEST_DEFAULT", "fallback"); got != "fallback" {
		t.Fatalf("envOrDefault() = %q, want fallback", got)
	}
	t.Setenv("AI_GRID_TEST_DEFAULT", "configured")
	if got := envOrDefault("AI_GRID_TEST_DEFAULT", "fallback"); got != "configured" {
		t.Fatalf("envOrDefault() = %q, want configured", got)
	}

	for _, tt := range []struct {
		value    string
		fallback bool
		want     bool
	}{
		{value: " true ", fallback: false, want: true},
		{value: "0", fallback: true, want: false},
		{value: "typo", fallback: true, want: true},
	} {
		t.Setenv("AI_GRID_TEST_BOOL", tt.value)
		if got := envBoolOrDefault("AI_GRID_TEST_BOOL", tt.fallback); got != tt.want {
			t.Errorf("envBoolOrDefault(%q, %t) = %t, want %t", tt.value, tt.fallback, got, tt.want)
		}
	}
}
