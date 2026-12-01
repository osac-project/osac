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

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
)

type credentialsFlow struct {
	source *TokenSource
}

func (f *credentialsFlow) run(ctx context.Context) (result *auth.Token, err error) {
	id, err := f.source.clientId.Resolve()
	if err != nil {
		return nil, err
	}
	secret := f.source.clientSecret
	if f.source.clientSecretFile != "" {
		secret, err = credentialFile(f.source.clientSecretFile).read("client secret")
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
		// Token holds tokenOwnership through the grant and its cache writes.
		f.source.grantedClientID = id
	}
	result = &auth.Token{
		Access:  tokenResponse.AccessToken,
		Refresh: tokenResponse.RefreshToken,
		Expiry:  f.source.secondsToTime(tokenResponse.ExpiresIn),
	}
	return
}
