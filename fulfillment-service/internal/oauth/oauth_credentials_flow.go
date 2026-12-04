/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package oauth

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/credentialfile"
)

type credentialsFlow struct {
	source         *TokenSource
	tokenOwnership chan struct{}
	// Accessed only while tokenOwnership is held.
	grantedClientID string
}

// tokenWithFileID serializes the rotation check and the token cache writes.
func (f *credentialsFlow) tokenWithFileID(ctx context.Context) (*auth.Token, error) {
	select {
	case f.tokenOwnership <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-f.tokenOwnership }()
	// Cancellation and acquisition can both be ready in the select.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Reusing a token avoids a grant, but only while it matches the current ID.
	// If the file is temporarily unreadable, keep the cached token. The next
	// grant still requires a readable file.
	id, err := f.source.clientId.Resolve()
	if err != nil {
		f.source.logger.WarnContext(ctx, "Could not read the client identifier file, keeping the cached token",
			slog.Any("error", err))
	} else if f.grantedClientID != "" && f.grantedClientID != id {
		if err := f.source.Invalidate(ctx); err != nil {
			return nil, fmt.Errorf("failed to clear the token of the previous client identifier: %w", err)
		}
		f.source.logger.InfoContext(ctx, "Client identifier changed, requesting a new token")
	}
	return f.source.token(ctx)
}

func (f *credentialsFlow) run(ctx context.Context) (result *auth.Token, err error) {
	id, err := f.source.clientId.Resolve()
	if err != nil {
		return nil, err
	}
	secret := f.source.clientSecret
	if f.source.clientSecretFile != "" {
		secret, err = credentialfile.Read(f.source.clientSecretFile, "client secret")
		if err != nil {
			return nil, err
		}
	}
	tokenRequest := tokenEndpointRequest{
		Audience:     f.source.audience,
		ClientId:     id,
		ClientSecret: secret,
		GrantType:    "client_credentials",
		Scope:        f.source.scopes,
	}
	tokenResponse, err := f.source.sendTokenForm(ctx, tokenRequest)
	if err != nil {
		return nil, err
	}
	if f.source.clientId.File != "" {
		// tokenWithFileID holds ownership through the grant and its cache writes.
		f.grantedClientID = id
	}
	result = &auth.Token{
		Access:  tokenResponse.AccessToken,
		Refresh: tokenResponse.RefreshToken,
		Expiry:  f.source.secondsToTime(tokenResponse.ExpiresIn),
	}
	return
}
