package http

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nifty-bytes/app-versions-controller/internal/config"
	"github.com/nifty-bytes/app-versions-controller/internal/http/controllers"
	"github.com/nifty-bytes/app-versions-controller/internal/http/middleware"
	"github.com/nifty-bytes/app-versions-controller/internal/models"
	"github.com/nifty-bytes/app-versions-controller/internal/oidc"
	"github.com/nifty-bytes/app-versions-controller/internal/repositories"
	"github.com/nifty-bytes/app-versions-controller/internal/services"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// fakeGitHub accepts tokens of the form "gh:<owner>/<repo>".
type fakeGitHub struct{}

func (fakeGitHub) IsIssuer(t string) bool { return strings.HasPrefix(t, "gh:") }
func (fakeGitHub) Verify(_ context.Context, t string) (*oidc.Claims, error) {
	repo := strings.TrimPrefix(t, "gh:")
	owner, _, _ := strings.Cut(repo, "/")
	if owner != "nifty-bytes" {
		return nil, oidc.ErrForbidden
	}
	return &oidc.Claims{Repository: repo, RepositoryOwner: owner, Ref: "refs/heads/main", SHA: "abc"}, nil
}

type fakeKube struct{}

func (fakeKube) ReviewToken(_ context.Context, t string) (string, bool, error) {
	if t == "sa-admin" {
		return "system:serviceaccount:ops:admin", true, nil
	}
	return "", false, nil
}

type memStore struct{ apps map[string]*models.App }

func (m *memStore) Get(_ context.Context, n string) (*models.App, error) {
	if a, ok := m.apps[n]; ok {
		c := *a
		return &c, nil
	}
	return nil, repositories.ErrNotFound
}
func (m *memStore) Save(_ context.Context, a *models.App) error { m.apps[a.Name] = a; return nil }
func (m *memStore) Delete(_ context.Context, n string) error    { delete(m.apps, n); return nil }
func (m *memStore) List(_ context.Context) ([]*models.App, error) {
	var out []*models.App
	for _, a := range m.apps {
		out = append(out, a)
	}
	return out, nil
}

type nopCM struct{}

func (nopCM) ApplyConfigMap(context.Context, string, string, map[string]string, map[string]string) error {
	return nil
}

func TestAPI(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{Environment: "development", Domain: "example.com",
		DefaultLimits: config.Limits{MaxReplicas: 3, MaxCPU: "2", MaxMemory: "4Gi"}}
	svc := services.NewApps(cfg, &memStore{apps: map[string]*models.App{}}, nopCM{}, nil, nil, log)
	var ready atomic.Bool
	auth := &middleware.Authenticator{GitHub: fakeGitHub{}, Kube: fakeKube{},
		AdminServiceAccounts: []string{"system:serviceaccount:ops:admin"}, Log: log}
	srv := httptest.NewServer(Routes(&controllers.Apps{Service: svc, Log: log},
		&controllers.Health{Version: "test", Ready: &ready}, auth, log))
	defer srv.Close()

	call := func(method, path, token, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	steps := []struct {
		method, path, token, body string
		want                      int
	}{
		{"GET", "/readyz", "", "", 503},
		{"PUT", "/api/v1/apps/authy", "", `{"tag":"v1"}`, 401},
		{"PUT", "/api/v1/apps/authy", "junk", `{"tag":"v1"}`, 401},
		{"PUT", "/api/v1/apps/authy", "gh:someone/authy", `{"tag":"v1"}`, 403},
		{"PUT", "/api/v1/apps/Bad_Name", "gh:nifty-bytes/authy", `{"tag":"v1"}`, 400},
		{"PUT", "/api/v1/apps/authy", "gh:nifty-bytes/authy", `{"tag":"v1"}`, 422},
		{"PUT", "/api/v1/apps/authy", "gh:nifty-bytes/authy", "tag: v1\ncomponents:\n  web: {}\n", 200},
		{"PUT", "/api/v1/apps/authy", "gh:nifty-bytes/other", `{"tag":"v2"}`, 403},
		{"GET", "/api/v1/apps/authy", "", "", 200},
		{"GET", "/api/v1/apps/missing", "", "", 404},
		{"POST", "/api/v1/apps/authy/lock", "gh:nifty-bytes/authy", "", 403},
		{"POST", "/api/v1/apps/authy/lock", "sa-admin", `{"reason":"incident"}`, 200},
		{"PUT", "/api/v1/apps/authy", "gh:nifty-bytes/authy", `{"tag":"v2"}`, 423},
		{"POST", "/api/v1/apps/authy/unlock", "sa-admin", "", 200},
		{"POST", "/api/v1/sync", "sa-admin", "", 200},
		{"DELETE", "/api/v1/apps/authy", "sa-admin", "", 204},
		{"GET", "/api/v1/apps", "", "", 200},
	}
	for _, s := range steps {
		if got, body := call(s.method, s.path, s.token, s.body); got != s.want {
			t.Fatalf("%s %s (%s): status %d, want %d: %s", s.method, s.path, s.token, got, s.want, body)
		}
	}

	_, body := call("GET", "/api/v1/apps", "", "")
	var list struct{ Apps []any }
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.Apps) != 0 {
		t.Fatalf("list after delete: %s", body)
	}

	var found bool
	for _, s := range spans.Ended() {
		if s.Name() == "PUT /api/v1/apps/{app}" {
			found = true
		}
	}
	if !found {
		t.Fatal("no server span named after the route")
	}
}
