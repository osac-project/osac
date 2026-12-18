package api

import (
	"net/http"

	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/hubauth"
	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/identity"
)

func hubCaller(id identity.Identity) hubauth.Caller {
	return hubauth.Caller{Subject: id.Subject, Username: id.PreferredUsername}
}

// getHubAuth implements GET /api/v1/hub-auth for the plugin frontend.
func (a *App) getHubAuth(w http.ResponseWriter, r *http.Request) {
	id, ok := identity.FromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "a valid OSAC access token is required")
		return
	}
	if !a.hubAuth.Enabled() {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, hubauth.StatusOK{OK: true})
		return
	}
	a.hubAuth.HandleStatus(w, r, hubCaller(id))
}

// oauthCallback implements GET /oauth/callback (public).
func (a *App) oauthCallback(w http.ResponseWriter, r *http.Request) {
	if !a.hubAuth.Enabled() {
		http.NotFound(w, r)
		return
	}
	a.hubAuth.HandleCallback(w, r)
}
