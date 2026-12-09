package controllers

import (
	"io"
	"log/slog"
	"net/http"

	"github.com/nifty-bytes/app-versions-controller/internal/http/middleware"
	"github.com/nifty-bytes/app-versions-controller/internal/models"
	"github.com/nifty-bytes/app-versions-controller/internal/services"
	"go.yaml.in/yaml/v4"
)

const maxBody = 1 << 20

// Apps serves /api/v1/apps.
type Apps struct {
	Service *services.Apps
	Log     *slog.Logger
}

// List handles GET /api/v1/apps.
func (c *Apps) List(w http.ResponseWriter, r *http.Request) {
	apps, err := c.Service.List(r.Context())
	if err != nil {
		writeError(w, r, c.Log, err)
		return
	}
	if apps == nil {
		apps = []*models.App{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": apps})
}

// Get handles GET /api/v1/apps/{app}.
func (c *Apps) Get(w http.ResponseWriter, r *http.Request) {
	name, ok := appName(w, r)
	if !ok {
		return
	}
	a, err := c.Service.Get(r.Context(), name)
	if err != nil {
		writeError(w, r, c.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// Put handles PUT /api/v1/apps/{app}. The body is JSON or YAML (models.PutRequest).
func (c *Apps) Put(w http.ResponseWriter, r *http.Request) {
	name, ok := appName(w, r)
	if !ok {
		return
	}
	var req models.PutRequest
	if !decode(w, r, &req, true) {
		return
	}
	id, _ := middleware.IdentityFrom(r.Context())
	a, err := c.Service.Put(r.Context(), id, name, req)
	if err != nil {
		writeError(w, r, c.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// Delete handles DELETE /api/v1/apps/{app}.
func (c *Apps) Delete(w http.ResponseWriter, r *http.Request) {
	name, ok := appName(w, r)
	if !ok {
		return
	}
	id, _ := middleware.IdentityFrom(r.Context())
	if err := c.Service.Delete(r.Context(), id, name); err != nil {
		writeError(w, r, c.Log, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Lock handles POST /api/v1/apps/{app}/lock with an optional {"reason": "..."} body.
func (c *Apps) Lock(w http.ResponseWriter, r *http.Request) { c.setLock(w, r, true) }

// Unlock handles POST /api/v1/apps/{app}/unlock.
func (c *Apps) Unlock(w http.ResponseWriter, r *http.Request) { c.setLock(w, r, false) }

func (c *Apps) setLock(w http.ResponseWriter, r *http.Request, locked bool) {
	name, ok := appName(w, r)
	if !ok {
		return
	}
	var req models.LockRequest
	if !decode(w, r, &req, false) {
		return
	}
	id, _ := middleware.IdentityFrom(r.Context())
	a, err := c.Service.SetLock(r.Context(), id, name, locked, req.Reason)
	if err != nil {
		writeError(w, r, c.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// Sync handles POST /api/v1/sync (admin): re-render the ConfigMap from the bucket.
func (c *Apps) Sync(w http.ResponseWriter, r *http.Request) {
	id, _ := middleware.IdentityFrom(r.Context())
	if !id.Admin {
		writeError(w, r, c.Log, services.ErrForbidden)
		return
	}
	if err := c.Service.Render(r.Context(), "api"); err != nil {
		writeError(w, r, c.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "synced"})
}

func appName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("app")
	if !services.ValidAppName(name) {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "app name must be a lower-case DNS label"})
		return "", false
	}
	return name, true
}

// decode reads a JSON or YAML body (JSON is valid YAML). An empty body is an
// error only when required.
func decode(w http.ResponseWriter, r *http.Request, out any, required bool) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, errorBody{Error: "request body too large"})
		return false
	}
	if len(body) == 0 {
		if required {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "request body is required"})
			return false
		}
		return true
	}
	if err := yaml.Unmarshal(body, out); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid body: " + err.Error()})
		return false
	}
	return true
}
