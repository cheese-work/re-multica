package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/middleware"
)

type configWriteGate string

const (
	configWritesOff     configWriteGate = "off"
	configWritesLog     configWriteGate = "log"
	configWritesEnforce configWriteGate = "enforce"
)

func configWriteGateFromEnv() configWriteGate {
	switch mode := configWriteGate(os.Getenv("MULTICA_CONFIG_WRITE_MODE")); mode {
	case configWritesLog, configWritesEnforce:
		return mode
	case "", configWritesOff:
	default:
		slog.Warn("unrecognized config write mode, using off")
	}
	return configWritesOff
}

func (gate configWriteGate) requireConfirmation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Preserve the existing Save flow until the browser can step up at Save.
		if gate == configWritesOff || middleware.IsPrimaryLoginSession(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		if gate == configWritesLog {
			principal, _ := middleware.PrincipalFromContext(r.Context())
			slog.Info("config write would require confirmation",
				"method", r.Method, "route", chi.RouteContext(r.Context()).RoutePattern(),
				"credential", principal.CredentialType, "user_id", principal.UserID,
				"task_id", principal.TaskID)
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":  "unsupported_confirmation_operation",
			"error": "This configuration change requires passkey confirmation. A card is unavailable for this operation. Open the corresponding settings in Multica.",
		})
	})
}

// configWriteRouter defaults new write registrations to the gate. Scoped
// content, reads transported as POST, and authentication protocols are marked at
// individual endpoint registrations.
type configWriteRouter struct {
	chi.Router
	gate configWriteGate
}

func (r configWriteRouter) With(m ...func(http.Handler) http.Handler) chi.Router {
	return configWriteRouter{Router: r.Router.With(m...), gate: r.gate}
}

func (r configWriteRouter) Group(fn func(chi.Router)) chi.Router {
	group := configWriteRouter{Router: r.Router.Group(nil), gate: r.gate}
	if fn != nil {
		fn(group)
	}
	return group
}

func (r configWriteRouter) Route(pattern string, fn func(chi.Router)) chi.Router {
	sub := r.Router.Route(pattern, func(sub chi.Router) {
		fn(configWriteRouter{Router: sub, gate: r.gate})
	})
	return configWriteRouter{Router: sub, gate: r.gate}
}

func (r configWriteRouter) Method(method, pattern string, handler http.Handler) {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		r.Router.Method(method, pattern, handler)
	default:
		r.Router.With(r.gate.requireConfirmation).Method(method, pattern, handler)
	}
}

func (r configWriteRouter) MethodFunc(method, pattern string, handler http.HandlerFunc) {
	r.Method(method, pattern, handler)
}

func (r configWriteRouter) Post(pattern string, handler http.HandlerFunc) {
	r.Method(http.MethodPost, pattern, handler)
}

func (r configWriteRouter) Put(pattern string, handler http.HandlerFunc) {
	r.Method(http.MethodPut, pattern, handler)
}

func (r configWriteRouter) Patch(pattern string, handler http.HandlerFunc) {
	r.Method(http.MethodPatch, pattern, handler)
}

func (r configWriteRouter) Delete(pattern string, handler http.HandlerFunc) {
	r.Method(http.MethodDelete, pattern, handler)
}

func (r configWriteRouter) Connect(pattern string, handler http.HandlerFunc) {
	r.Method(http.MethodConnect, pattern, handler)
}

func (r configWriteRouter) Trace(pattern string, handler http.HandlerFunc) {
	r.Method(http.MethodTrace, pattern, handler)
}

func (r configWriteRouter) Query(pattern string, handler http.HandlerFunc) {
	r.Router.With(r.gate.requireConfirmation).Query(pattern, handler)
}

func (r configWriteRouter) Handle(pattern string, handler http.Handler) {
	r.Router.With(r.gate.requireConfirmation).Handle(pattern, handler)
}

func (r configWriteRouter) HandleFunc(pattern string, handler http.HandlerFunc) {
	r.Handle(pattern, handler)
}

func (r configWriteRouter) Mount(pattern string, handler http.Handler) {
	r.Router.With(r.gate.requireConfirmation).Mount(pattern, handler)
}

func nonConfigWrite(r chi.Router) chi.Router {
	if guarded, ok := r.(configWriteRouter); ok {
		r = guarded.Router
	}
	return r.With(markNonConfigWrite)
}

func markNonConfigWrite(next http.Handler) http.Handler { return next }
