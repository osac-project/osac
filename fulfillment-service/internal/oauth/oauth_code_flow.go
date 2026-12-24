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
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/google/go-querystring/query"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
)

type codeFlow struct {
	source    *TokenSource
	logger    *slog.Logger
	listener  FlowListener
	codeChan  chan string
	errorChan chan error
	waitDone  chan struct{}
	state     string
}

const manualLoginPathPrefix = "/osac/login/"

type authEndpointRequest struct {
	ClientId            string   `json:"client_id,omitempty" url:"client_id,omitempty"`
	CodeChallenge       string   `json:"code_challenge,omitempty" url:"code_challenge,omitempty"`
	CodeChallengeMethod string   `json:"code_challenge_method,omitempty" url:"code_challenge_method,omitempty"`
	RedirectUri         string   `json:"redirect_uri,omitempty" url:"redirect_uri,omitempty"`
	ResponseType        string   `json:"response_type,omitempty" url:"response_type,omitempty"`
	Scope               []string `json:"scope,omitempty" url:"scope,omitempty,space"`
	State               string   `json:"state,omitempty" url:"state,omitempty"`
	LoginHint           string   `json:"login_hint,omitempty" url:"login_hint,omitempty"`
}

func (f *codeFlow) run(ctx context.Context) (result *auth.Token, err error) {
	// Generate the verifier and the challenge:
	verifier, challenge := f.source.generateVerifier()
	f.logger.DebugContext(
		ctx,
		"Generated PKCE code verifier and challenge",
		slog.String("!verifier", verifier),
		slog.String("!challenge", challenge),
	)

	// Generate the random state:
	f.state = f.source.generateState()
	f.logger.DebugContext(
		ctx,
		"Generated PKCE code state",
		slog.String("!state", f.state),
	)

	// Start the local HTTP server to handle the redirect:
	f.codeChan = make(chan string)
	f.errorChan = make(chan error)
	f.waitDone = make(chan struct{})
	var stopWaitingOnce sync.Once
	stopWaiting := func() {
		stopWaitingOnce.Do(func() { close(f.waitDone) })
	}
	defer stopWaiting()

	server, redirectUri, err := f.startServer(ctx)
	if err != nil {
		f.logger.ErrorContext(
			ctx,
			"Failed to start redirect server",
			slog.Any("error", err),
		)
		return
	}
	defer func() {
		// The handler reports its result before its response is sent, so wait for the response. Browsers can keep
		// other connections open, so don't wait long, and not at all if the flow has been cancelled.
		shutdownCtx, cancel := context.WithTimeout(ctx, redirectServerShutdownTimeout)
		defer cancel()
		err := server.Shutdown(shutdownCtx)
		if err != nil {
			err = server.Close()
		}
		if err != nil {
			f.logger.ErrorContext(
				ctx,
				"Failed to stop redirect server",
				slog.Any("error", err),
			)
		}
	}()

	// Calculate the authorization URL and open it in the browser:
	authRequest := authEndpointRequest{
		ClientId:            f.source.clientId.Value,
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		RedirectUri:         redirectUri,
		ResponseType:        "code",
		Scope:               f.source.scopes,
		State:               f.state,
		LoginHint:           ParseEmailLoginHint(f.source.username),
	}
	authQuery, err := query.Values(authRequest)
	if err != nil {
		return
	}
	authUri := fmt.Sprintf("%s?%s", f.source.authEndpoint, authQuery.Encode())

	// The local link keeps the e-mail out of terminal output, logs, and the browser
	// opener. Opening it redirects the browser to the full authorization request.
	fallbackServer, displayAuthUri, err := f.startFallbackServer(ctx, authUri)
	if err != nil {
		f.logger.ErrorContext(
			ctx,
			"Failed to start local authorization server",
			slog.Any("error", err),
		)
		return
	}
	defer func() {
		err := fallbackServer.Close()
		if err != nil {
			f.logger.ErrorContext(
				ctx,
				"Failed to stop local authorization server",
				slog.Any("error", err),
			)
		}
	}()
	f.logger.DebugContext(
		ctx,
		"Generated local authorization link",
		slog.String("!uri", displayAuthUri),
	)
	err = f.listener.Start(ctx, FlowStartEvent{
		Flow:             CodeFlow,
		AuthorizationUri: displayAuthUri,
	})
	if err != nil {
		f.logger.ErrorContext(
			ctx,
			"Failed to start code flow",
			slog.Any("error", err),
		)
		return
	}
	f.logger.DebugContext(
		ctx,
		"Opening browser",
		slog.String("!url", displayAuthUri),
	)
	err = f.source.openFunc(ctx, displayAuthUri)
	if err != nil {
		// Keep the local redirect server alive: the user can complete the flow with
		// the local link shown by the listener. Do not log the opener error because
		// external opener implementations may echo the URL they were given.
		f.logger.WarnContext(
			ctx,
			"Failed to open browser automatically",
			slog.String("!url", displayAuthUri),
			slog.String("error", "browser opener failed"),
		)
		err = nil
	}

	// Wait till the redirect server receives the authorization code, or an error occurs:
	f.logger.DebugContext(
		ctx,
		"Waiting for code or error",
	)
	var code string
	select {
	case code = <-f.codeChan:
		f.logger.DebugContext(
			ctx,
			"Successfully obtained code",
			slog.String("!code", code),
		)
	case err = <-f.errorChan:
		f.logger.ErrorContext(
			ctx,
			"Failed to obtain code",
			slog.Any("error", err),
		)
	case <-ctx.Done():
		f.logger.ErrorContext(
			ctx,
			"Context expired while waiting for code",
			slog.Any("error", ctx.Err()),
		)
		err = ctx.Err()
	case <-time.After(f.source.timeout):
		f.logger.ErrorContext(
			ctx,
			"Timeout waiting for code",
		)
		err = errors.New("timeout waiting for code")
	}
	stopWaiting()
	if err != nil {
		listenerErr := f.listener.End(ctx, FlowEndEvent{
			Outcome: false,
		})
		if listenerErr != nil {
			f.logger.ErrorContext(
				ctx,
				"Failed to receive code",
				slog.Any("error", err),
			)
			err = listenerErr
		}
		return
	}

	// Exchange the authorization code for the access token::
	tokenResponse, err := f.source.sendTokenForm(ctx, tokenEndpointRequest{
		ClientId:     f.source.clientId.Value,
		Code:         code,
		CodeVerifier: verifier,
		GrantType:    "authorization_code",
		RedirectUri:  redirectUri,
	})
	if err != nil {
		listenerErr := f.listener.End(ctx, FlowEndEvent{
			Outcome: false,
		})
		if listenerErr != nil {
			f.logger.ErrorContext(
				ctx,
				"Failed send token request",
				slog.Any("error", err),
			)
			err = listenerErr
		}
		return
	}

	// Notify user of authentication success:
	err = f.listener.End(ctx, FlowEndEvent{
		Outcome: true,
	})
	if err != nil {
		return
	}

	// Return the token:
	result = &auth.Token{
		Access:  tokenResponse.AccessToken,
		Refresh: tokenResponse.RefreshToken,
		Expiry:  f.source.secondsToTime(tokenResponse.ExpiresIn),
	}
	f.logger.DebugContext(
		ctx,
		"Successfully exchanged code for token",
		slog.Any("!access", result.Access),
		slog.Any("!refresh", result.Refresh),
		slog.Time("expiry", result.Expiry),
	)
	return
}

func (f *codeFlow) startLocalHTTPServer(
	ctx context.Context, address string, handler http.Handler,
) (*http.Server, string, error) {
	listener, err := network.NewListener().
		SetLogger(f.logger).
		SetNetwork("tcp").
		SetAddress(address).
		Build()
	if err != nil {
		return nil, "", fmt.Errorf("failed to create listener: %w", err)
	}

	actualAddress := listener.Addr().String()
	server := &http.Server{
		Handler:           handler,
		Addr:              actualAddress,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			f.logger.ErrorContext(
				ctx,
				"Local HTTP server error",
				slog.Any("error", err),
			)
		}
	}()
	return server, actualAddress, nil
}

func (f *codeFlow) startFallbackServer(ctx context.Context, authUri string) (*http.Server, string, error) {
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, "", fmt.Errorf("failed to generate authorization link token: %w", err)
	}
	path := manualLoginPathPrefix + base64.RawURLEncoding.EncodeToString(token)

	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, authUri, http.StatusTemporaryRedirect)
	})

	server, actualAddress, err := f.startLocalHTTPServer(ctx, "127.0.0.1:0", mux)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create local authorization listener: %w", err)
	}
	return server, fmt.Sprintf("http://%s%s", actualAddress, path), nil
}

func (f *codeFlow) startServer(ctx context.Context) (server *http.Server, redirectUri string, err error) {
	parsedUri, err := url.Parse(f.source.redirectUri)
	if err != nil {
		err = fmt.Errorf("failed to parse redirect URI '%s': %w", f.source.redirectUri, err)
		return
	}
	address := parsedUri.Host

	server, actualAddress, err := f.startLocalHTTPServer(ctx, address, http.HandlerFunc(f.serve))
	if err != nil {
		return
	}

	if address != actualAddress {
		host, _, splitErr := net.SplitHostPort(address)
		if splitErr != nil {
			host = address
		}
		_, actualPort, _ := net.SplitHostPort(actualAddress)
		actualAddress = net.JoinHostPort(host, actualPort)
		parsedUri.Host = actualAddress
		redirectUri = parsedUri.String()
	} else {
		redirectUri = f.source.redirectUri
	}
	logger := f.logger.With(slog.String("address", actualAddress))
	logger.DebugContext(ctx, "Created and started redirect listener")
	return
}

func (f *codeFlow) serve(w http.ResponseWriter, r *http.Request) {
	// Get the context from the request:
	ctx := r.Context()

	// Log the request:
	query := r.URL.Query()
	f.logger.DebugContext(
		ctx,
		"Received redirect request",
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
		slog.Any("!query", query),
	)

	// Check for error parameter:
	errorCode := query.Get("error")
	errorDescription := query.Get("error_description")
	if errorCode != "" {
		f.logger.DebugContext(
			ctx,
			"Received error redirect request",
			slog.String("error", errorCode),
			slog.String("error_description", errorDescription),
		)
		w.WriteHeader(http.StatusBadRequest)
		err := f.source.templatingEngine.Execute(w, "auth_error.html", map[string]any{
			"Code":        errorCode,
			"Description": errorDescription,
		})
		if err != nil {
			f.logger.ErrorContext(
				ctx,
				"Failed to render error template",
				slog.Any("error", err),
			)
			fmt.Fprint(w, "Authentication failed")
		}
		err = &endpointError{
			ErrorCode:        errorCode,
			ErrorDescription: errorDescription,
		}
		f.sendError(err)
		return
	}

	// Check that we have an authorization code:
	code := query.Get("code")
	if code == "" {
		w.WriteHeader(http.StatusBadRequest)
		renderErr := f.source.templatingEngine.Execute(w, "no_code.html", nil)
		if renderErr != nil {
			f.logger.ErrorContext(
				ctx,
				"Failed to render no code template",
				slog.Any("error", renderErr),
			)
			fmt.Fprint(w, "Authentication failed")
		}
		f.sendError(errors.New("no authorization code received"))
		return
	}

	// Verify state to prevent CSRF attacks:
	state := query.Get("state")
	if state != f.state {
		w.WriteHeader(http.StatusBadRequest)
		renderErr := f.source.templatingEngine.Execute(w, "state_mismatch.html", nil)
		if renderErr != nil {
			f.logger.ErrorContext(
				ctx,
				"Failed to render state mismatch template",
				slog.Any("error", renderErr),
			)
			fmt.Fprint(w, "Authentication failed")
		}
		f.sendError(errors.New("state mismatch"))
		return
	}

	// Success response:
	w.WriteHeader(http.StatusOK)
	renderErr := f.source.templatingEngine.Execute(w, "auth_success.html", nil)
	if renderErr != nil {
		f.logger.ErrorContext(
			ctx,
			"Failed to render auth_success template",
			slog.Any("error", renderErr),
		)
	}

	// Send the code:
	f.logger.DebugContext(
		ctx,
		"Sending code",
		slog.String("!code", code),
	)
	f.sendCode(code)
	f.logger.DebugContext(
		ctx,
		"Sent code",
		slog.String("!code", code),
	)
}

// redirectServerShutdownTimeout is the maximum time to wait for the redirect server to send its responses.
const redirectServerShutdownTimeout = time.Second

func (f *codeFlow) sendCode(code string) {
	select {
	case f.codeChan <- code:
	case <-f.waitDone:
	}
}

func (f *codeFlow) sendError(err error) {
	select {
	case f.errorChan <- err:
	case <-f.waitDone:
	}
}
