// Package http wires the routes and the HTTP server.
package http

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/nifty-bytes/app-versions-controller/internal/http/controllers"
	"github.com/nifty-bytes/app-versions-controller/internal/http/middleware"
)

// Routes returns the full handler.
func Routes(apps *controllers.Apps, health *controllers.Health, auth *middleware.Authenticator, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health.Liveness)
	mux.HandleFunc("GET /readyz", health.Readiness)
	mux.HandleFunc("GET /version", health.VersionInfo)

	mux.HandleFunc("GET /api/v1/apps", apps.List)
	mux.HandleFunc("GET /api/v1/apps/{app}", apps.Get)
	mux.HandleFunc("PUT /api/v1/apps/{app}", auth.Require(apps.Put))
	mux.HandleFunc("DELETE /api/v1/apps/{app}", auth.Require(apps.Delete))
	mux.HandleFunc("POST /api/v1/apps/{app}/lock", auth.Require(apps.Lock))
	mux.HandleFunc("POST /api/v1/apps/{app}/unlock", auth.Require(apps.Unlock))
	mux.HandleFunc("POST /api/v1/sync", auth.Require(apps.Sync))

	return middleware.Observe(mux, log)
}

// NewServer returns an http.Server with sane timeouts.
func NewServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}
