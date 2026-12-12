package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/osac/proxy/config"
)

func TestValidatePluginConfig_RFC1035IDs(t *testing.T) {
	valid := []string{"a", "a1", "a-b", "a" + strings.Repeat("b", 61) + "1"}
	for _, id := range valid {
		t.Run(id, func(t *testing.T) {
			if err := validatePluginConfig([]pluginDefinition{{ID: id, URL: "https://frontend.example.com"}}, false); err != nil {
				t.Fatalf("validatePluginConfig(%q): %v", id, err)
			}
		})
	}

	invalid := []string{"", "1abc", "-abc", "abc-", "UPPER", "has.dot", "under_score", strings.Repeat("a", 64)}
	for _, id := range invalid {
		t.Run("reject_"+id, func(t *testing.T) {
			if err := validatePluginConfig([]pluginDefinition{{ID: id, URL: "https://frontend.example.com"}}, false); err == nil {
				t.Fatalf("validatePluginConfig(%q) succeeded, want error", id)
			}
		})
	}
}

func TestValidatePluginConfig_RequiresUniqueIDsAndValidURLs(t *testing.T) {
	valid := []pluginDefinition{
		{ID: "inventory", URL: "https://frontend.example.com/plugins/inventory"},
		{ID: "orders", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: "https://orders-backend.example.com/"}},
	}
	if err := validatePluginConfig(valid, false); err != nil {
		t.Fatalf("validatePluginConfig(valid): %v", err)
	}

	tests := []struct {
		name    string
		plugins []pluginDefinition
	}{
		{
			name: "duplicate_id",
			plugins: []pluginDefinition{
				{ID: "inventory", URL: "https://one.example.com"},
				{ID: "inventory", URL: "https://two.example.com"},
			},
		},
		{name: "relative_frontend_url", plugins: []pluginDefinition{{ID: "inventory", URL: "/plugin.js"}}},
		{name: "unsupported_frontend_scheme", plugins: []pluginDefinition{{ID: "inventory", URL: "ftp://frontend.example.com"}}},
		{name: "frontend_user_info", plugins: []pluginDefinition{{ID: "inventory", URL: "https://user:password@frontend.example.com"}}},
		{name: "frontend_query", plugins: []pluginDefinition{{ID: "inventory", URL: "https://frontend.example.com?token=value"}}},
		{name: "frontend_fragment", plugins: []pluginDefinition{{ID: "inventory", URL: "https://frontend.example.com#section"}}},
		{name: "frontend_empty_query", plugins: []pluginDefinition{{ID: "inventory", URL: "https://frontend.example.com?"}}},
		{name: "frontend_empty_fragment", plugins: []pluginDefinition{{ID: "inventory", URL: "https://frontend.example.com#"}}},
		{name: "backend_path", plugins: []pluginDefinition{{ID: "inventory", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: "https://backend.example.com/api"}}}},
		{name: "backend_query", plugins: []pluginDefinition{{ID: "inventory", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: "https://backend.example.com?token=value"}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validatePluginConfig(test.plugins, false); err == nil {
				t.Fatal("validatePluginConfig() succeeded, want validation error")
			}
		})
	}
}

func TestValidatePluginConfig_RequiresHTTPSByDefaultWithUnifiedOptIn(t *testing.T) {
	tests := []struct {
		name              string
		plugin            pluginDefinition
		allowInsecureHTTP bool
		wantErr           bool
	}{
		{
			name:   "https_frontend_and_backend",
			plugin: pluginDefinition{ID: "inventory", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: "https://backend.example.com"}},
		},
		{
			name:    "reject_http_frontend_by_default",
			plugin:  pluginDefinition{ID: "inventory", URL: "http://frontend.example.com"},
			wantErr: true,
		},
		{
			name:              "allow_http_frontend_with_unified_opt_in",
			plugin:            pluginDefinition{ID: "inventory", URL: "http://frontend.example.com"},
			allowInsecureHTTP: true,
		},
		{
			name:    "reject_http_backend_by_default",
			plugin:  pluginDefinition{ID: "inventory", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: "http://backend.example.com"}},
			wantErr: true,
		},
		{
			name:              "allow_http_backend_with_unified_opt_in",
			plugin:            pluginDefinition{ID: "inventory", URL: "https://frontend.example.com", Backend: &pluginBackend{URL: "http://backend.example.com"}},
			allowInsecureHTTP: true,
		},
		{
			name:              "allow_http_frontend_and_backend_with_one_opt_in",
			plugin:            pluginDefinition{ID: "inventory", URL: "http://frontend.example.com", Backend: &pluginBackend{URL: "http://backend.example.com"}},
			allowInsecureHTTP: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validatePluginConfig([]pluginDefinition{test.plugin}, test.allowInsecureHTTP)
			if (err != nil) != test.wantErr {
				t.Fatalf("validatePluginConfig() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestLoadPluginConfig_InsecureConfigOptInAppliesToFrontendAndBackend(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "plugins.yaml")
	if err := os.WriteFile(configPath, []byte("plugins:\n  - id: inventory\n    url: http://frontend.example.com\n    backend:\n      url: http://backend.example.com\n"), 0o600); err != nil {
		t.Fatalf("write plugin config: %v", err)
	}

	previousPluginsInsecure := config.PluginsInsecure
	t.Cleanup(func() { config.PluginsInsecure = previousPluginsInsecure })
	config.PluginsInsecure = false
	if _, err := loadPluginConfig(configPath); err == nil {
		t.Fatal("loadPluginConfig() succeeded with PluginsInsecure=false, want HTTPS validation error")
	}

	config.PluginsInsecure = true
	plugins, err := loadPluginConfig(configPath)
	if err != nil {
		t.Fatalf("loadPluginConfig() with PluginsInsecure=true: %v", err)
	}
	if len(plugins) != 1 || plugins[0].URL != "http://frontend.example.com" || plugins[0].Backend == nil || plugins[0].Backend.URL != "http://backend.example.com" {
		t.Fatalf("loadPluginConfig() = %#v, want configured HTTP plugin frontend and plugin backend", plugins)
	}

	config.PluginsInsecure = false
	if _, err := loadPluginConfig(configPath); err == nil {
		t.Fatal("loadPluginConfig() accepted HTTP URLs with PluginsInsecure=false")
	}
}

func TestPluginSourcesHandler_ReturnsOnlyPublicSourcesWithoutCaching(t *testing.T) {
	handler := pluginSourcesHandler([]pluginDefinition{
		{ID: "inventory", URL: "https://inventory.example.com", Backend: &pluginBackend{URL: "https://inventory-backend.example.com"}},
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/plugins", nil)
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var sources []map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &sources); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(sources) != 1 {
		t.Fatalf("got %d sources, want 1", len(sources))
	}
	if len(sources[0]) != 2 || sources[0]["id"] == nil || sources[0]["url"] == nil {
		t.Fatalf("source fields = %v, want only id and url", sources[0])
	}
	if _, ok := sources[0]["backend"]; ok {
		t.Fatalf("response leaked plugin backend configuration: %v", sources[0])
	}
}

func TestPluginCSP_ContainsUniqueExactFrontendOriginsOnly(t *testing.T) {
	plugins := []pluginDefinition{
		{ID: "inventory", URL: "https://plugins.example.com/inventory/remoteEntry.js", Backend: &pluginBackend{URL: "https://inventory-backend.example.com"}},
		{ID: "orders", URL: "https://plugins.example.com/orders/remoteEntry.js"},
		{ID: "reports", URL: "https://reports.example.com/plugins/remoteEntry.js"},
	}
	want := "default-src 'self'; script-src 'self' https://plugins.example.com https://reports.example.com; style-src 'self' https://plugins.example.com https://reports.example.com; font-src 'self' https://plugins.example.com https://reports.example.com; connect-src 'self' https://plugins.example.com https://reports.example.com data:"
	if got := pluginCSP(plugins); got != want {
		t.Fatalf("pluginCSP() = %q, want %q", got, want)
	}
}

func TestPluginCSP_WithoutPluginsAllowsOnlySelf(t *testing.T) {
	want := "default-src 'self'; script-src 'self'; style-src 'self'; font-src 'self'; connect-src 'self' data:"
	if got := pluginCSP(nil); got != want {
		t.Fatalf("pluginCSP(nil) = %q, want %q", got, want)
	}
}
