package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/hub"
	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/identity"
	oidcvalidator "github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/oidc"
	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/perses"
	"github.com/ai-grid-cloud/ai-grid-provider-console/bff/internal/relay"
)

// requireIdentity rejects API calls without a caller token and stores the
// identity on the context, for the provider-admin check and the relays.
func (a *App) requireIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := a.headers.Extract(r.Header)
		if err != nil {
			if relay.Handles(r.URL.Path) {
				relay.WriteError(w, http.StatusUnauthorized, err.Error())
				return
			}
			if perses.Handles(r.URL.Path) {
				perses.WriteError(w, http.StatusUnauthorized, err.Error())
				return
			}
			writeError(w, http.StatusUnauthorized, err.Error())
			return
		}
		if info, ok := r.Context().Value(requestInfoKey{}).(*requestInfo); ok {
			info.user = id.Username
		}
		next.ServeHTTP(w, r.WithContext(identity.WithIdentity(r.Context(), id)))
	})
}

// requireProviderAdmin lets a call through only when the hub says the caller
// may post to the non-resource URL /ai-grid/provider-console
// (hub.ProviderAdminCheck, asked with the token kube-auth-proxy forwards,
// whether the caller signed in with a session cookie or sent a bearer token),
// reads as well as writes. The chart's
// ai-grid-provider-admin ClusterRole grants that right, and cluster-admin
// holds it. The backend acts with its own ServiceAccount and authorizes
// nothing yet, and kube-auth-proxy admits any OpenShift login, so without
// this any signed-in user could read every cluster and organization and write
// through the backend's rights. It guards /api/v1, the Perses relay and the
// Connect relay alike (Handler). GET /user and GET /config stay open (and
// HEAD, which net/http routes to the same handlers): the UI needs them to say
// who the caller is.
func (a *App) requireProviderAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.URL.Path == APIPrefix+"/user" || r.URL.Path == APIPrefix+"/config") {
			next.ServeHTTP(w, r)
			return
		}
		id, _ := identity.FromContext(r.Context())
		allowed, err := a.hub.CanI(r.Context(), id.Token(), hub.ProviderAdminCheck)
		switch {
		case errors.Is(err, hub.ErrUnauthorized):
			a.respondError(w, r, Errorf(http.StatusUnauthorized, "the hub rejected the credentials; log in again"))
		case err != nil:
			a.respondError(w, r, fmt.Errorf("%w: provider-admin check for %s: %w", errHub, id.Username, err))
		case !allowed:
			a.respondError(w, r, Errorf(http.StatusForbidden, "this console is only for provider admins, users the hub's ai-grid-provider-admin role allows, and the hub says you are not one"))
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// requireOIDCIdentity validates the bearer token supplied by the OSAC BFF and
// derives identity claims from the verified access token.
func (a *App) requireOIDCIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			a.respondError(w, r, Errorf(http.StatusUnauthorized, "a valid OSAC access token is required"))
			return
		}
		principal, err := a.oidc.Validate(r.Context(), parts[1])
		if err != nil {
			if errors.Is(err, oidcvalidator.ErrUnavailable) {
				a.respondError(w, r, Errorf(http.StatusServiceUnavailable, "OSAC identity validation is temporarily unavailable"))
				return
			}
			a.respondError(w, r, Errorf(http.StatusUnauthorized, "the OSAC access token is invalid or expired"))
			return
		}
		id := identity.NewPlugin(parts[1], principal.Username, principal.Email, principal.Groups, principal.IsOSACAdmin)
		id.Subject = principal.Subject
		id.PreferredUsername = principal.PreferredUsername
		if info, ok := r.Context().Value(requestInfoKey{}).(*requestInfo); ok {
			info.user = id.Username
		}
		next.ServeHTTP(w, r.WithContext(identity.WithIdentity(r.Context(), id)))
	})
}

// requireOSACAdmin gates plugin API calls with the same admin-role mapping as
// OSAC UI. The user and config endpoints remain readable so the page can learn
// whether to offer admin-only actions.
func (a *App) requireOSACAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.URL.Path == APIPrefix+"/user" || r.URL.Path == APIPrefix+"/config") {
			next.ServeHTTP(w, r)
			return
		}
		id, _ := identity.FromContext(r.Context())
		if !id.ProviderAdmin {
			a.respondError(w, r, Errorf(http.StatusForbidden, "this console requires the OSAC admin role"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// recoverPanic turns a panic into a 500 and logs the stack. A panic after the
// answer was under way (committedPanic, from compress) is logged the same way,
// but the connection is cut instead: the 500 can no longer be sent.
func (a *App) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				// A handler aborting an answer it already started (the Perses relay when
				// the browser goes away or Perses stops mid-answer): net/http closes the
				// connection without logging it, and a 500 can no longer be sent.
				// logRequests has logged the request as aborted.
				panic(http.ErrAbortHandler)
			}
			committed, isCommitted := rec.(committedPanic)
			if isCommitted {
				rec = committed.value
			}
			a.logger.Error("panic serving request", "method", r.Method, "path", r.URL.Path, "panic", fmt.Sprint(rec), "stack", string(debug.Stack()))
			if isCommitted {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Connection", "close")
			writeError(w, http.StatusInternalServerError, "internal server error")
		}()
		next.ServeHTTP(w, r)
	})
}

// committedPanic is a panic after the answer's status reached the connection,
// as compress passes it on: value is what the handler panicked with.
type committedPanic struct{ value any }

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController (the relay's flushes, gzipWriter's)
// reach the connection's writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// requestInfo is who and which request a log line is about. logRequests puts
// it on the context with the request id; requireIdentity, which runs later,
// fills in the user once the proxy headers are read.
type requestInfo struct {
	id   string
	user string
}

type requestInfoKey struct{}

// log is the logger for lines about r: with the request id the client got in
// X-Request-Id and the forwarded user name (never the token), so a line such
// as "request failed" says which admin asked what.
func (a *App) log(r *http.Request) *slog.Logger {
	info, ok := r.Context().Value(requestInfoKey{}).(*requestInfo)
	if !ok {
		return a.logger
	}
	if info.user == "" {
		return a.logger.With("id", info.id)
	}
	return a.logger.With("id", info.id, "user", info.user)
}

// isProbe reports whether the path is one the kubelet or a load balancer polls.
func isProbe(path string) bool { return path == "/readyz" || path == "/healthcheck" }

// logRequests emits one line per request with a request id the client also gets, and the
// user once requireIdentity knows it. A successful probe logs at Debug: the kubelet asks
// every few seconds, thousands of lines a day that say nothing. A handler that panics (an
// aborted answer, or a bug recoverPanic turns into a 500) still gets its line, as "request
// aborted" with the status sent so far.
func (a *App) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &requestInfo{id: newRequestID()}
		w.Header().Set("X-Request-Id", info.id)
		r = r.WithContext(context.WithValue(r.Context(), requestInfoKey{}, info))
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		completed := false
		defer func() {
			// No recover here: the panic goes on to recoverPanic with its stack intact.
			if !completed {
				a.log(r).Warn("request aborted", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration", time.Since(start).Round(time.Millisecond))
			}
		}()
		next.ServeHTTP(rec, r)
		completed = true
		level := slog.LevelInfo
		if isProbe(r.URL.Path) && rec.status < http.StatusBadRequest {
			level = slog.LevelDebug
		}
		a.log(r).Log(r.Context(), level, "request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration", time.Since(start).Round(time.Millisecond))
	})
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
