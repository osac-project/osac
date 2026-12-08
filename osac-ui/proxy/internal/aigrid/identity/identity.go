// Package identity holds claims established by the OSAC OIDC verifier.
package identity

import (
	"context"
	"fmt"
)

// Identity is the authenticated caller and the token forwarded to the backend.
type Identity struct {
	Username      string
	Email         string
	Groups        []string
	ProviderAdmin bool
	token         string
}

// Token returns the caller's bearer token, forwarded to the backend.
func (i Identity) Token() string { return i.token }

// String hides the token from logs and error messages.
func (i Identity) String() string {
	return fmt.Sprintf("Identity{user:%q groups:%d token:[REDACTED]}", i.Username, len(i.Groups))
}

// New constructs an identity from verified OSAC access-token claims.
func New(token, username, email string, groups []string, isOSACAdmin bool) Identity {
	return Identity{
		Username:      username,
		Email:         email,
		Groups:        append([]string(nil), groups...),
		ProviderAdmin: isOSACAdmin,
		token:         token,
	}
}

type contextKey struct{}

// WithIdentity stores the identity on the context.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, contextKey{}, id)
}

// FromContext returns the identity stored by WithIdentity.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(contextKey{}).(Identity)
	return id, ok && id.token != ""
}
