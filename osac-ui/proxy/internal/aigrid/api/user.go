package api

import (
	"net/http"

	"github.com/osac/proxy/internal/aigrid/identity"
)

// User is the signed-in caller as the UI shows it.
type User struct {
	Username        string   `json:"username"`
	Email           string   `json:"email,omitempty"`
	Groups          []string `json:"groups"`
	IsProviderAdmin bool     `json:"isProviderAdmin"`
}

// getUser returns the identity established by the verified OSAC access token.
func (a *App) getUser(w http.ResponseWriter, r *http.Request) {
	id, _ := identity.FromContext(r.Context())
	groups := id.Groups
	if groups == nil {
		groups = []string{}
	}
	writeData(w, http.StatusOK, User{
		Username:        id.Username,
		Email:           id.Email,
		Groups:          groups,
		IsProviderAdmin: id.ProviderAdmin,
	})
}
