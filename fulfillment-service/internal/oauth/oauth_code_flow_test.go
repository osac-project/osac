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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/ghttp"
	"go.uber.org/mock/gomock"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/templating"
	"github.com/osac-project/osac/fulfillment-service/internal/text"
)

var authorizationHTTPClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

var _ = Describe("OAuth code flow", func() {
	var (
		ctx                  context.Context
		ctrl                 *gomock.Controller
		store                auth.TokenStore
		server               *Server
		listener             *MockFlowListener
		lastAuthorizationURI string
	)

	BeforeEach(func() {
		var err error

		// Create the context:
		ctx = context.Background()
		lastAuthorizationURI = ""

		// Create the mock controller:
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		// Create an empty token store:
		store, err = auth.NewMemoryTokenStore().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Create the server that responds to the discovery requests any number of times. Other responses will
		// be added in specific tests.
		server = NewServer()
		DeferCleanup(server.Close)
		server.RouteToHandler(
			http.MethodGet,
			"/.well-known/oauth-authorization-server",
			RespondWithJSONEncoded(
				http.StatusOK,
				&ServerMetadata{
					Issuer:                server.URL(),
					TokenEndpoint:         fmt.Sprintf("%s/token", server.URL()),
					AuthorizationEndpoint: fmt.Sprintf("%s/auth", server.URL()),
				},
				http.Header{
					"Content-Type": {
						"application/json",
					},
				},
			),
		)

		// Create a mock listener that accepts any event:
		listener = NewMockFlowListener(ctrl)
		listener.EXPECT().Start(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, event FlowStartEvent) error {
				Expect(event.AuthorizationUri).ToNot(BeEmpty())
				Expect(event.AuthorizationUri).ToNot(ContainSubstring("login_hint="))
				return nil
			}).
			AnyTimes()
		listener.EXPECT().End(gomock.Any(), gomock.Any()).
			Return(nil).
			AnyTimes()
	})

	// sendRedirect sends a redirect request to the given URI with the the given query parameters.
	sendRedirect := func(redirectUri string, redirectQuery url.Values) {
		redirectUri = fmt.Sprintf("%s?%s", redirectUri, redirectQuery.Encode())
		response, err := http.Get(redirectUri)
		Expect(err).ToNot(HaveOccurred())
		_, err = io.Copy(io.Discard, response.Body)
		Expect(err).ToNot(HaveOccurred())
		err = response.Body.Close()
		Expect(err).ToNot(HaveOccurred())
	}

	// redirectWithOverrides sends a request to the redirect URI with the the required query parameters,
	// and with the possibility to override some of them.
	redirectWithOverrides := func(authUri string, overrides map[string]any) {
		defer GinkgoRecover()

		// Parse the URI:
		parsedAuthUri, err := url.Parse(authUri)
		Expect(err).ToNot(HaveOccurred())

		// Get the redirect URI from the query parameters:
		authQuery := parsedAuthUri.Query()
		redirectUri := authQuery.Get("redirect_uri")
		Expect(redirectUri).ToNot(BeEmpty())

		// Get the state and the PKCE code challenge:
		state := authQuery.Get("state")
		Expect(state).ToNot(BeEmpty())
		challenge := authQuery.Get("code_challenge")
		Expect(challenge).ToNot(BeEmpty())

		// Add the parameters that are necessary for a correct redirect request:
		redirectQuery := url.Values{}
		redirectQuery.Set("code", "my_code")
		redirectQuery.Set("state", state)
		redirectQuery.Set("code_challenge", challenge)

		// Replace the parameters with the given overrides. If the override is nil then the original parameter
		// is completely, otherwise it is replaced by the result of converting the override to a string.
		for name, value := range overrides {
			switch value := value.(type) {
			case nil:
				redirectQuery.Del(name)
			default:
				redirectQuery.Set(name, fmt.Sprintf("%v", value))
			}
		}

		// Send the request to the redirect URI:
		sendRedirect(redirectUri, redirectQuery)
	}

	// redirectWithError sends a request to the redirect URI with the the required query parameters,
	redirectWithError := func(authUri, errorCode, errorDescription string) {
		defer GinkgoRecover()

		// Parse the URI:
		parsedAuthUri, err := url.Parse(authUri)
		Expect(err).ToNot(HaveOccurred())

		// Get the query parameters:
		authQuery := parsedAuthUri.Query()
		redirectUri := authQuery.Get("redirect_uri")
		Expect(redirectUri).ToNot(BeEmpty())

		// Prepare the parameters for the redirect URI:
		redirectQuery := url.Values{}
		redirectQuery.Set("error", errorCode)
		redirectQuery.Set("error_description", errorDescription)

		// Send the request to the redirect URI:
		redirectUri = fmt.Sprintf("%s?%s", redirectUri, redirectQuery.Encode())
		response, err := http.Get(redirectUri)
		Expect(err).ToNot(HaveOccurred())
		_, err = io.Copy(io.Discard, response.Body)
		Expect(err).ToNot(HaveOccurred())
		err = response.Body.Close()
		Expect(err).ToNot(HaveOccurred())
	}

	authorizationURI := func(localURI string) string {
		defer GinkgoRecover()

		response, err := authorizationHTTPClient.Get(localURI)
		Expect(err).ToNot(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusTemporaryRedirect))
		Expect(response.Header.Get("Cache-Control")).To(Equal("no-store"))
		location := response.Header.Get("Location")
		Expect(response.Body.Close()).To(Succeed())
		Expect(location).ToNot(BeEmpty())
		return location
	}

	openAuthorization := func(ctx context.Context, localURI string) error {
		lastAuthorizationURI = authorizationURI(localURI)
		go redirectWithOverrides(lastAuthorizationURI, nil)
		return nil
	}
	openAuthorizationWithError := func(ctx context.Context, localURI string) error {
		lastAuthorizationURI = authorizationURI(localURI)
		go redirectWithError(lastAuthorizationURI, "my_error", "My error")
		return nil
	}
	openAuthorizationWithOverrides := func(overrides map[string]any) func(context.Context, string) error {
		return func(ctx context.Context, localURI string) error {
			lastAuthorizationURI = authorizationURI(localURI)
			go redirectWithOverrides(lastAuthorizationURI, overrides)
			return nil
		}
	}

	respondWithToken := RespondWithJSONEncoded(
		http.StatusOK,
		tokenEndpointResponse{
			AccessToken:  "my_access_token",
			RefreshToken: "my_refresh_token",
			ExpiresIn:    3600,
			TokenType:    "Bearer",
		},
		http.Header{
			"Content-Type": {
				"application/json",
			},
		},
	)

	respondWithError := RespondWithJSONEncoded(
		http.StatusBadRequest,
		endpointError{
			ErrorCode:        "my_error",
			ErrorDescription: "My error",
		},
		http.Header{
			"Content-Type": {
				"application/json",
			},
		},
	)

	It("Generates authorization URL with the required parameters", func() {
		// Create the source using a open function saves the authorization URL, so that we can verify it
		// later. Note that the function also returns an error. That is so that we don't need to mock the
		// rest of the interactions with the server.
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetScopes("read", "write").
			SetListener(listener).
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(HaveOccurred())

		// Verify that the authorization URL contain all the parameters:
		Expect(lastAuthorizationURI).ToNot(BeEmpty())
		parsedAuthUri, err := url.Parse(lastAuthorizationURI)
		Expect(err).ToNot(HaveOccurred())
		authQuery := parsedAuthUri.Query()

		By("Having client identifier", func() {
			clientId := authQuery.Get("client_id")
			Expect(clientId).To(Equal("my_client"))
		})

		By("Not having client secret", func() {
			Expect(authQuery).ToNot(HaveKey("client_secret"))
		})

		By("Having resonse type", func() {
			responseType := authQuery.Get("response_type")
			Expect(responseType).To(Equal("code"))
		})

		By("Having scopes", func() {
			scopes := authQuery.Get("scope")
			Expect(scopes).To(Equal("read write"))
		})

		By("Having redirect URI", func() {
			redirectUri := authQuery.Get("redirect_uri")
			Expect(redirectUri).ToNot(BeEmpty())
		})

		By("Having state", func() {
			state := authQuery.Get("state")
			Expect(state).ToNot(BeEmpty())
		})

		By("Having code challenge", func() {
			codeChallenge := authQuery.Get("code_challenge")
			Expect(codeChallenge).ToNot(BeEmpty())
		})

		By("Having code challenge method", func() {
			codeChallengeMethod := authQuery.Get("code_challenge_method")
			Expect(codeChallengeMethod).To(Equal("S256"))
		})
	})

	assertAuthorizationLoginHint := func(username, expectedHint string) {
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetUsername(username).
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = source.Token(ctx)
		Expect(err).To(HaveOccurred())

		parsedAuthUri, parseErr := url.Parse(lastAuthorizationURI)
		Expect(parseErr).ToNot(HaveOccurred())
		if expectedHint == "" {
			Expect(parsedAuthUri.Query()).ToNot(HaveKey("login_hint"))
			return
		}
		Expect(parsedAuthUri.Query().Get("login_hint")).To(Equal(expectedHint))
	}

	It("Sends the e-mail as the login hint", func() {
		assertAuthorizationLoginHint("my-user@example.com", "my-user@example.com")
	})

	It("Does not send a login hint for a plain username", func() {
		assertAuthorizationLoginHint("my-user", "")
	})

	It("Keeps a private local fallback usable when opening the browser fails", func() {
		server.AppendHandlers(respondWithToken)

		fallbackListener := NewMockFlowListener(ctrl)
		var localFallbackURI string
		fallbackListener.EXPECT().Start(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, event FlowStartEvent) error {
				localFallbackURI = event.AuthorizationUri
				Expect(event.AuthorizationUri).To(ContainSubstring("/osac/login"))
				Expect(event.AuthorizationUri).ToNot(ContainSubstring("login_hint="))
				Expect(event.AuthorizationUri).ToNot(ContainSubstring("my-user@example.com"))
				return nil
			}).Times(1)
		fallbackListener.EXPECT().End(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, event FlowEndEvent) error {
				Expect(event.Outcome).To(BeTrue())
				return nil
			}).Times(1)

		var browserURI string
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(fallbackListener).
			SetRedirectUri("http://localhost:0/osac/login").
			SetUsername("my-user@example.com").
			SetOpenFunc(func(ctx context.Context, localURI string) error {
				browserURI = authorizationURI(localURI)
				go func() {
					defer GinkgoRecover()
					invalidURI := strings.Replace(localFallbackURI, "/osac/login/", "/osac/login/invalid-", 1)
					invalidResponse, invalidErr := authorizationHTTPClient.Get(invalidURI)
					Expect(invalidErr).ToNot(HaveOccurred())
					Expect(invalidResponse.StatusCode).To(Equal(http.StatusNotFound))
					Expect(invalidResponse.Body.Close()).To(Succeed())

					response, requestErr := authorizationHTTPClient.Get(localFallbackURI)
					Expect(requestErr).ToNot(HaveOccurred())
					Expect(response.StatusCode).To(Equal(http.StatusTemporaryRedirect))
					Expect(response.Header.Get("Cache-Control")).To(Equal("no-store"))
					Expect(response.Header.Get("Location")).To(Equal(browserURI))
					Expect(response.Body.Close()).To(Succeed())
					redirectWithOverrides(browserURI, nil)
				}()
				return fmt.Errorf("failed to open %s", localURI)
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())

		token, err := source.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(token.Access).To(Equal("my_access_token"))

		parsedBrowserURI, parseErr := url.Parse(browserURI)
		Expect(parseErr).ToNot(HaveOccurred())
		Expect(parsedBrowserURI.Query().Get("login_hint")).To(Equal("my-user@example.com"))
		Expect(browserURI).To(ContainSubstring("login_hint=my-user%40example.com"))

		parsedLocalURI, localParseErr := url.Parse(localFallbackURI)
		Expect(localParseErr).ToNot(HaveOccurred())
		Expect(parsedLocalURI.Hostname()).To(Equal("127.0.0.1"))
		Expect(parsedLocalURI.Path).To(HavePrefix("/osac/login/"))
		Expect(parsedLocalURI.Path).ToNot(Equal("/osac/login/"))
		Expect(localFallbackURI).ToNot(ContainSubstring("login_hint="))
		Expect(localFallbackURI).ToNot(ContainSubstring("my-user@example.com"))

	})

	It("Returns the context error when the code-flow wait is cancelled", func() {
		cancelledCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(func(_ context.Context, _ string) error {
				cancel()
				return nil
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		flow, ok := source.flowRunner.(*codeFlow)
		Expect(ok).To(BeTrue())

		_, err = source.Token(cancelledCtx)
		Expect(err).To(MatchError(context.Canceled))
		Expect(flow.waitDone).To(BeClosed())
	})

	It("Stops callback delivery after the code-flow wait exits", func() {
		engine, err := templating.NewEngine().
			SetLogger(logger).
			AddFS(templatesFS).
			Build()
		Expect(err).ToNot(HaveOccurred())

		flow := &codeFlow{
			source:    &TokenSource{templatingEngine: engine},
			logger:    logger,
			codeChan:  make(chan string),
			errorChan: make(chan error),
			waitDone:  make(chan struct{}),
			state:     "state",
		}
		close(flow.waitDone)

		request := httptest.NewRequest(http.MethodGet, "/callback?code=my-code&state=state", nil)
		response := httptest.NewRecorder()
		completed := make(chan struct{})
		go func() {
			defer close(completed)
			flow.serve(response, request)
		}()

		Eventually(completed).Should(BeClosed())
	})

	It("Returns an error when the redirect requests contains an error", func() {
		// Create the source using a open function that produces an error:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: my_error: My error"))
	})

	It("Returns an error when the redirect requests doesn't contain a code", func() {
		// Create the source using a open function that removes the code:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorizationWithOverrides(map[string]any{
				"code": nil,
			})).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: no authorization code received"))
	})

	It("Returns an error when the redirect requests has an incorrect state", func() {
		// Create the source using a open function that sets an incorrect state:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorizationWithOverrides(map[string]any{
				"state": "junk",
			})).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: state mismatch"))
	})

	It("Returns an error when the timeout is reached", func() {
		// Create the source with a short timeout, and with an open function that doesn't send the redirect
		// request:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetTimeout(1 * time.Millisecond).
			SetOpenFunc(func(ctx context.Context, authUri string) error {
				return nil
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())
		flow, ok := source.flowRunner.(*codeFlow)
		Expect(ok).To(BeTrue())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: timeout waiting for code"))
		Expect(flow.waitDone).To(BeClosed())
	})

	It("Sends the token request", func() {
		// Prepare the server to check the request and send a valid token:
		server.AppendHandlers(
			CombineHandlers(
				func(w http.ResponseWriter, r *http.Request) {
					// Check the request method and path:
					Expect(r.Method).To(Equal(http.MethodPost))
					Expect(r.URL.Path).To(Equal("/token"))

					// Check the content type, and parse the form:
					Expect(r.Header.Get("Content-Type")).To(Equal("application/x-www-form-urlencoded"))
					err := r.ParseForm()
					Expect(err).ToNot(HaveOccurred())

					// Check the form:
					Expect(r.Form.Get("client_id")).To(Equal("my_client"))
					Expect(r.Form.Get("code")).To(Equal("my_code"))
					Expect(r.Form.Get("code_verifier")).ToNot(BeEmpty())
					Expect(r.Form.Get("grant_type")).To(Equal("authorization_code"))
					Expect(r.Form.Get("redirect_uri")).To(MatchRegexp("^http://"))
				},
				respondWithToken,
			),
		)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorization).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("Returns the token generated by the authorization server", func() {
		// Prepare the server to respond with a valid token:
		server.AppendHandlers(respondWithToken)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorization).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		token, err := source.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(token).ToNot(BeNil())
		Expect(token.Access).To(Equal("my_access_token"))
		Expect(token.Refresh).To(Equal("my_refresh_token"))
		Expect(token.Expiry).To(BeTemporally("~", time.Now().Add(3600*time.Second), time.Second))
	})

	It("Sends the complete response to the browser before stopping the redirect server", func() {
		// Prepare the server to respond with a valid token:
		server.AppendHandlers(respondWithToken)

		// The handler writes this message after handing over the code and before its response is sent. Holding it
		// there lets the rest of the flow finish first:
		holder := &messageHolder{
			message: "Sent code",
			delay:   200 * time.Millisecond,
		}

		// Create the source with an open function that keeps the response received by the browser:
		type result struct {
			status int
			body   []byte
			err    error
		}
		results := make(chan result, 1)
		source, err := NewTokenSource().
			SetLogger(slog.New(holder)).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(func(ctx context.Context, localURI string) error {
				browserURI := authorizationURI(localURI)
				parsedAuthUri, err := url.Parse(browserURI)
				if err != nil {
					return err
				}
				authQuery := parsedAuthUri.Query()
				redirectQuery := url.Values{}
				redirectQuery.Set("code", "my_code")
				redirectQuery.Set("state", authQuery.Get("state"))
				go func() {
					response, err := http.Get(authQuery.Get("redirect_uri") + "?" + redirectQuery.Encode())
					if err != nil {
						results <- result{err: err}
						return
					}
					defer response.Body.Close()
					body, err := io.ReadAll(response.Body)
					results <- result{status: response.StatusCode, body: body, err: err}
				}()
				return nil
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).ToNot(HaveOccurred())

		// Verify that the browser received the page:
		var received result
		Eventually(results, 5*time.Second).Should(Receive(&received))
		Expect(received.err).ToNot(HaveOccurred())
		Expect(received.status).To(Equal(http.StatusOK))
		Expect(received.body).ToNot(BeEmpty())
		Expect(holder.held.Load()).To(BeTrue())
	})

	It("Doesn't wait for open browser connections when the flow is cancelled", func() {
		// Create the source with an open function that leaves a connection open without sending a request, like the
		// ones that browsers open in advance, and then cancels the flow:
		flowCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(func(ctx context.Context, localURI string) error {
				browserURI := authorizationURI(localURI)
				parsedAuthUri, err := url.Parse(browserURI)
				if err != nil {
					return err
				}
				parsedRedirectUri, err := url.Parse(parsedAuthUri.Query().Get("redirect_uri"))
				if err != nil {
					return err
				}
				conn, err := net.Dial("tcp", parsedRedirectUri.Host)
				if err != nil {
					return err
				}
				DeferCleanup(conn.Close)
				cancel()
				return ctx.Err()
			}).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		start := time.Now()
		_, err = source.Token(flowCtx)
		Expect(err).To(MatchError(context.Canceled))
		Expect(time.Since(start)).To(BeNumerically("<", redirectServerShutdownTimeout))
	})

	It("Returns the token error returned by the authorization server", func() {
		// Prepare the server to respond with a valid token:
		server.AppendHandlers(respondWithError)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorization).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		token, err := source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: my_error: My error"))
		Expect(token).To(BeNil())
	})

	It("Returns a generic error when the authorization server returns an unexpected response", func() {
		// Prepare the server to respond with an HTML error page:
		server.AppendHandlers(
			RespondWith(
				http.StatusBadGateway,
				text.Dedent(`
					<!DOCTYPE html>
					<html>
					<body>
					<h1>Bad gateway</h1>
					</body>
					</html>
				`),
				http.Header{
					"Content-Type": {
						"text/html",
					},
				},
			),
		)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorization).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		token, err := source.Token(ctx)
		Expect(err).To(MatchError(MatchRegexp(
			"^failed to obtain token: unexpected response code 502 from endpoint '.*'",
		)))
		Expect(token).To(BeNil())
	})

	It("Calls the listener's start and end methods for success", func() {
		// Prepare the server to respond with a valid token:
		server.AppendHandlers(respondWithToken)

		// Prepare a listener that verifies the events:
		listener = NewMockFlowListener(ctrl)
		listener.EXPECT().Start(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, event FlowStartEvent) error {
				// Verify the fields that are used by the code flow:
				Expect(event.Flow).To(Equal(CodeFlow))
				Expect(event.AuthorizationUri).ToNot(BeEmpty())

				// Make sure that the fields that aren't used by the code flow are empty:
				Expect(event.UserCode).To(BeEmpty())
				Expect(event.ExpiresIn).To(BeZero())
				Expect(event.VerificationUri).To(BeEmpty())
				Expect(event.VerificationUriComplete).To(BeEmpty())

				return nil
			}).
			Times(1)
		listener.EXPECT().End(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, event FlowEndEvent) error {
				Expect(event.Outcome).To(BeTrue())
				return nil
			}).
			Times(1)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorization).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).ToNot(HaveOccurred())
	})

	It("Calls the listener's start and end methods for failure", func() {
		// Prepare the server to respond with a valid token:
		server.AppendHandlers(respondWithToken)

		// Prepare a listener that verifies the events:
		listener = NewMockFlowListener(ctrl)
		listener.EXPECT().Start(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, event FlowStartEvent) error {
				// Verify the fields that are used by the code flow:
				Expect(event.Flow).To(Equal(CodeFlow))
				Expect(event.AuthorizationUri).ToNot(BeEmpty())

				// Make sure that the fields that aren't used by the code flow are empty:
				Expect(event.UserCode).To(BeEmpty())
				Expect(event.ExpiresIn).To(BeZero())
				Expect(event.VerificationUri).To(BeEmpty())
				Expect(event.VerificationUriComplete).To(BeEmpty())

				return nil
			}).
			Times(1)
		listener.EXPECT().End(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, event FlowEndEvent) error {
				Expect(event.Outcome).To(BeFalse())
				return nil
			}).
			Times(1)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		token, err := source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: my_error: My error"))
		Expect(token).To(BeNil())
	})

	It("Returns an error if the listener's start method fails", func() {
		// Prepare the server to respond with a valid token:
		server.AppendHandlers(respondWithToken)

		// Prepare a listener that verifies the events:
		listener = NewMockFlowListener(ctrl)
		listener.EXPECT().Start(gomock.Any(), gomock.Any()).
			Return(errors.New("my listener start error")).
			Times(1)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorization).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		token, err := source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: my listener start error"))
		Expect(token).To(BeNil())
	})

	It("Returns an error if the listener's end method fails", func() {
		// Prepare the server to respond with a valid token:
		server.AppendHandlers(respondWithToken)

		// Prepare a listener that verifies the events:
		listener = NewMockFlowListener(ctrl)
		listener.EXPECT().Start(gomock.Any(), gomock.Any()).
			Return(nil).
			Times(1)
		listener.EXPECT().End(gomock.Any(), gomock.Any()).
			Return(errors.New("my listener end error")).
			Times(1)

		// Create the source:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorization).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		token, err := source.Token(ctx)
		Expect(err).To(MatchError("failed to obtain token: my listener end error"))
		Expect(token).To(BeNil())
	})

	It("Uses the default redirect URI when not explicitly set", func() {
		// Create the source and capture the authorization URI to verify the redirect URI:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(HaveOccurred())

		// Parse the authorization URI and verify the redirect URI uses localhost with a random port:
		parsedAuthUri, err := url.Parse(lastAuthorizationURI)
		Expect(err).ToNot(HaveOccurred())
		authQuery := parsedAuthUri.Query()
		redirectUri := authQuery.Get("redirect_uri")
		Expect(redirectUri).To(MatchRegexp(`^http://localhost:\d+$`))
	})

	It("Uses the custom redirect URI when explicitly set", func() {
		// Create the source with a custom redirect URI:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetRedirectUri("http://localhost:9876").
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(HaveOccurred())

		// Parse the authorization URI and verify the redirect URI uses the custom address:
		parsedAuthUri, err := url.Parse(lastAuthorizationURI)
		Expect(err).ToNot(HaveOccurred())
		authQuery := parsedAuthUri.Query()
		redirectUri := authQuery.Get("redirect_uri")
		Expect(redirectUri).To(Equal("http://localhost:9876"))
	})

	It("Preserves the path in the redirect URI", func() {
		// Create the source with a redirect URI that includes a path:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetRedirectUri("http://localhost:9876/callback").
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(HaveOccurred())

		// Parse the authorization URI and verify the redirect URI preserves the path:
		parsedAuthUri, err := url.Parse(lastAuthorizationURI)
		Expect(err).ToNot(HaveOccurred())
		authQuery := parsedAuthUri.Query()
		redirectUri := authQuery.Get("redirect_uri")
		Expect(redirectUri).To(Equal("http://localhost:9876/callback"))
	})

	It("Uses random port when redirect URI has port 0", func() {
		// Create the source with a redirect URI that has port 0:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetRedirectUri("http://localhost:0").
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(HaveOccurred())

		// Parse the authorization URI and verify the redirect URI uses localhost with a dynamically
		// allocated port (not 0):
		parsedAuthUri, err := url.Parse(lastAuthorizationURI)
		Expect(err).ToNot(HaveOccurred())
		authQuery := parsedAuthUri.Query()
		redirectUri := authQuery.Get("redirect_uri")
		Expect(redirectUri).To(MatchRegexp(`^http://localhost:\d+$`))
		Expect(redirectUri).ToNot(Equal("http://localhost:0"))
	})

	It("Preserves path when using random port", func() {
		// Create the source with a redirect URI that has port 0 and a path:
		source, err := NewTokenSource().
			SetLogger(logger).
			SetStore(store).
			SetIssuer(server.URL()).
			SetFlow(CodeFlow).
			SetClientId("my_client").
			SetListener(listener).
			SetRedirectUri("http://localhost:0/oauth/callback").
			SetOpenFunc(openAuthorizationWithError).
			Build()
		Expect(err).ToNot(HaveOccurred())

		// Request the token:
		_, err = source.Token(ctx)
		Expect(err).To(HaveOccurred())

		// Parse the authorization URI and verify the redirect URI preserves the path with dynamic port:
		parsedAuthUri, err := url.Parse(lastAuthorizationURI)
		Expect(err).ToNot(HaveOccurred())
		authQuery := parsedAuthUri.Query()
		redirectUri := authQuery.Get("redirect_uri")
		Expect(redirectUri).To(MatchRegexp(`^http://localhost:\d+/oauth/callback$`))
		Expect(redirectUri).ToNot(ContainSubstring(":0/"))
	})
})

// messageHolder is a log handler that delays the code that writes a given message.
type messageHolder struct {
	message string
	delay   time.Duration
	held    atomic.Bool
}

func (h *messageHolder) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h *messageHolder) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == h.message {
		h.held.Store(true)
		time.Sleep(h.delay)
	}
	return nil
}

func (h *messageHolder) WithAttrs([]slog.Attr) slog.Handler {
	return h
}

func (h *messageHolder) WithGroup(string) slog.Handler {
	return h
}
