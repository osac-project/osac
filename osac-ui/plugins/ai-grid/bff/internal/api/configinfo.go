package api

import (
	"net/http"

	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/config"
)

// ConsoleConfig is the deployment configuration the frontend needs at startup.
type ConsoleConfig struct {
	GridEndpoint       string `json:"gridEndpoint"`
	MapTileURL         string `json:"mapTileUrl"`
	MapTileAttribution string `json:"mapTileAttribution"`
	BillingURL         string `json:"billingUrl"`
	Version            string `json:"version"`
	// FakeBackend tells the UI the backend runs on fake infrastructure: it
	// shows its fake-backend banner, and no login proxy runs.
	FakeBackend bool `json:"fakeBackend"`
	// Monitoring says whether /perses/api reaches a Perses server, and the one project it
	// reads, whose dashboard-*-admin objects are the Monitoring tabs (always set when enabled).
	Monitoring MonitoringConfig `json:"monitoring"`
	// Models holds the Deploy model wizard's settings.
	Models     ModelsConfig `json:"models"`
	APIRouting string       `json:"apiRouting,omitempty"`
}

// MonitoringConfig is the Monitoring page's part of ConsoleConfig.
type MonitoringConfig struct {
	Enabled         bool   `json:"enabled"`
	PersesProject   string `json:"persesProject"`
	HubOAuthEnabled bool   `json:"hubOAuthEnabled,omitempty"`
}

// ModelsConfig is the Models pages' part of ConsoleConfig.
type ModelsConfig struct {
	// Hardware is the wizard's Hardware list, MODEL_HARDWARE or the built-in one; never empty.
	Hardware []config.ModelHardware `json:"hardware"`
}

func (a *App) consoleConfig() ConsoleConfig {
	return ConsoleConfig{
		GridEndpoint:       a.cfg.GridEndpoint,
		MapTileURL:         a.cfg.MapTileURL,
		MapTileAttribution: a.cfg.MapTileAttribution,
		BillingURL:         a.cfg.BillingURL,
		Version:            Version,
		FakeBackend:        a.cfg.FakeBackend,
		Monitoring: MonitoringConfig{
			Enabled: a.perses != nil, PersesProject: a.cfg.PersesProject, HubOAuthEnabled: a.hubAuth.Enabled(),
		},
		Models: ModelsConfig{Hardware: a.cfg.ModelHardware},
	}
}

func (a *App) getConfig(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeData(w, http.StatusOK, a.consoleConfig())
}

func (a *App) getProviderConfig(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg := a.consoleConfig()
	cfg.APIRouting = a.cfg.APIRouting
	writeData(w, http.StatusOK, cfg)
}
