/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
)

// TokenExchanger obtains a public API token for the same user represented by an MCP token.
// The MCP token must never be sent to Fulfillment's public API.
type TokenExchanger interface {
	Exchange(ctx context.Context, subjectToken string, subject *jwt.Token) (string, error)
}

// TokenExchangerFunc adapts a function for tests and alternate OAuth providers.
type TokenExchangerFunc func(context.Context, string, *jwt.Token) (string, error)

func (f TokenExchangerFunc) Exchange(ctx context.Context, subjectToken string, subject *jwt.Token) (string, error) {
	return f(ctx, subjectToken, subject)
}

var (
	errOAuthTokenExchangeUnavailable              = errors.New("OAuth token exchange is unavailable")
	errOAuthTokenExchangeCallerIdentityChanged    = errors.New("OAuth token exchange changed the caller identity")
	errOAuthTokenExchangeCallerPermissionsChanged = errors.New("OAuth token exchange changed the caller permissions")
)

type loggingTokenExchanger struct {
	delegate TokenExchanger
	logger   *slog.Logger
}

func withTokenExchangeLogging(delegate TokenExchanger, logger *slog.Logger) TokenExchanger {
	return &loggingTokenExchanger{delegate: delegate, logger: logger}
}

func (e *loggingTokenExchanger) Exchange(
	ctx context.Context, subjectToken string, subject *jwt.Token,
) (string, error) {
	token, err := e.delegate.Exchange(ctx, subjectToken, subject)
	if err != nil && ctx.Err() == nil && e.logger != nil {
		e.logger.WarnContext(ctx, "MCP token exchange failed",
			slog.String("request_id", toolRequestIDFromContext(ctx)),
			slog.String("reason_category", tokenExchangeFailureCategory(err)),
		)
	}
	return token, err
}

func tokenExchangeFailureCategory(err error) string {
	switch {
	case errors.Is(err, errOAuthTokenExchangeUnavailable):
		return "exchange_unavailable"
	case errors.Is(err, errOAuthTokenExchangeCallerIdentityChanged):
		return "caller_identity_mismatch"
	case errors.Is(err, errOAuthTokenExchangeCallerPermissionsChanged):
		return "caller_permissions_mismatch"
	default:
		return "exchange_rejected"
	}
}

type oauthTokenExchanger struct {
	endpoint     string
	clientID     string
	clientSecret string
	client       *http.Client
	validator    auth.JwtValidator
}

func newOAuthTokenExchanger(endpoint, clientID, clientSecret string, client *http.Client, validator auth.JwtValidator) (TokenExchanger, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, errors.New("OAuth token exchange endpoint must be an HTTPS URL")
	}
	if clientID == "" || clientSecret == "" || client == nil || validator == nil {
		return nil, errors.New("OAuth token exchange client credentials, HTTP client, and API token validator are required")
	}
	safeClient := *client
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if safeClient.Timeout == 0 {
		safeClient.Timeout = 10 * time.Second
	}
	return &oauthTokenExchanger{endpoint: endpoint, clientID: clientID, clientSecret: clientSecret, client: &safeClient, validator: validator}, nil
}

func (e *oauthTokenExchanger) Exchange(
	ctx context.Context, subjectToken string, subject *jwt.Token,
) (string, error) {
	token, _, err := e.ExchangeWithExpiration(ctx, subjectToken, subject)
	return token, err
}

func (e *oauthTokenExchanger) ExchangeWithExpiration(
	ctx context.Context, subjectToken string, subject *jwt.Token,
) (string, time.Time, error) {
	if subjectToken == "" || subject == nil {
		return "", time.Time{}, errors.New("MCP caller token is missing")
	}
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":        {subjectToken},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:access_token"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, errors.New("cannot prepare OAuth token exchange")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	// OAuth client IDs may be URLs and therefore contain a colon. RFC 6749 §2.3.1
	// requires form-encoding each credential before constructing Basic auth.
	credentials := url.QueryEscape(e.clientID) + ":" + url.QueryEscape(e.clientSecret)
	request.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	response, err := e.client.Do(request)
	if err != nil {
		return "", time.Time{}, errOAuthTokenExchangeUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= http.StatusInternalServerError {
			return "", time.Time{}, errOAuthTokenExchangeUnavailable
		}
		// Authorization server error bodies may contain tokens and identity data.
		return "", time.Time{}, fmt.Errorf("OAuth token exchange failed with HTTP %d", response.StatusCode)
	}
	var result struct {
		AccessToken     string `json:"access_token"`
		IssuedTokenType string `json:"issued_token_type"`
		TokenType       string `json:"token_type"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil || len(body) > 64<<10 || json.Unmarshal(body, &result) != nil || result.AccessToken == "" ||
		result.AccessToken == subjectToken ||
		result.IssuedTokenType != "urn:ietf:params:oauth:token-type:access_token" || !strings.EqualFold(result.TokenType, "Bearer") {
		return "", time.Time{}, errors.New("OAuth token exchange returned an invalid access token response")
	}
	apiToken, err := e.validator.Validate(ctx, result.AccessToken)
	if err != nil {
		return "", time.Time{}, errors.New("OAuth token exchange returned an invalid API token")
	}
	if err := sameCaller(subject, apiToken); err != nil {
		return "", time.Time{}, err
	}
	expiration, err := apiToken.Claims.GetExpirationTime()
	if err != nil || expiration == nil {
		return "", time.Time{}, errors.New("OAuth token exchange returned an API token without expiration")
	}
	return result.AccessToken, expiration.Time, nil
}

func sameCaller(source, target *jwt.Token) error {
	sourceSubject, sourceErr := source.Claims.GetSubject()
	targetSubject, targetErr := target.Claims.GetSubject()
	sourceIssuer, sourceIssuerErr := source.Claims.GetIssuer()
	targetIssuer, targetIssuerErr := target.Claims.GetIssuer()
	if sourceErr != nil || targetErr != nil || sourceSubject == "" || sourceSubject != targetSubject ||
		sourceIssuerErr != nil || targetIssuerErr != nil || sourceIssuer == "" || sourceIssuer != targetIssuer {
		return errOAuthTokenExchangeCallerIdentityChanged
	}
	sourceContext, sourceErr := auth.ExtractAuthContext(source)
	targetContext, targetErr := auth.ExtractAuthContext(target)
	if sourceErr != nil || targetErr != nil {
		return errOAuthTokenExchangeCallerPermissionsChanged
	}
	// Each token's audience is validated separately. The exchange can change the
	// OAuth client and audience while preserving the caller's permissions.
	sourceContext.AuthorizedParty, targetContext.AuthorizedParty = "", ""
	sourceContext.ClientID, targetContext.ClientID = "", ""
	sourceContext.Audiences, targetContext.Audiences = nil, nil
	sourceContext.RealmAccess = normalizeRealmRoleOrder(sourceContext.RealmAccess)
	targetContext.RealmAccess = normalizeRealmRoleOrder(targetContext.RealmAccess)
	if !reflect.DeepEqual(sourceContext, targetContext) {
		return errOAuthTokenExchangeCallerPermissionsChanged
	}
	targetExpiry, err := target.Claims.GetExpirationTime()
	if err != nil || targetExpiry == nil || !targetExpiry.After(time.Now()) {
		return errors.New("OAuth token exchange returned an expired API token")
	}
	return nil
}

// Realm role order does not affect authorization. Sort copies so the original
// token claims and all other authorization fields remain unchanged.
func normalizeRealmRoleOrder(realmAccess map[string]any) map[string]any {
	roles, ok := realmAccess["roles"].([]any)
	if !ok || len(roles) < 2 {
		return realmAccess
	}
	for _, role := range roles {
		if _, ok := role.(string); !ok {
			return realmAccess
		}
	}
	sorted := slices.Clone(roles)
	slices.SortFunc(sorted, func(a, b any) int {
		return strings.Compare(a.(string), b.(string))
	})
	result := maps.Clone(realmAccess)
	result["roles"] = sorted
	return result
}
