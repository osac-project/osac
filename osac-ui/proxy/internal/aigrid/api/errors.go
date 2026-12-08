package api

import (
	"errors"
	"net/http"

	"github.com/osac/proxy/internal/aigrid/perses"
	"github.com/osac/proxy/internal/aigrid/relay"
)

// statusError carries an HTTP status chosen by the handler.
type statusError struct {
	status  int
	message string
}

func (e *statusError) Error() string { return e.message }

// Errorf builds an error that maps to a specific HTTP status.
func Errorf(status int, message string) error {
	return &statusError{status: status, message: message}
}

// respondError maps an error to a status and writes it.
func (a *App) respondError(w http.ResponseWriter, r *http.Request, err error) {
	code, message := classify(err)
	if code >= http.StatusInternalServerError {
		a.log(r).Error("request failed", "method", r.Method, "path", r.URL.Path, "status", code, "error", err)
	} else {
		a.log(r).Debug("request rejected", "method", r.Method, "path", r.URL.Path, "status", code, "error", err)
	}
	if relay.Handles(r.URL.Path) {
		// The provider-admin check in front of the Connect relay: the browser's
		// Connect client reads a Connect error, not the JSON API's envelope.
		relay.WriteError(w, code, message)
		return
	}
	if perses.Handles(r.URL.Path) {
		// The same in front of the Perses relay: the Perses components read a string "message".
		perses.WriteError(w, code, message)
		return
	}
	writeError(w, code, message)
}

// classify maps a handler error to an HTTP status.
func classify(err error) (int, string) {
	var se *statusError
	if errors.As(err, &se) {
		return se.status, se.message
	}
	return http.StatusInternalServerError, "internal server error"
}
