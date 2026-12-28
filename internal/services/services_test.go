package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/nifty-bytes/app-versions-controller/internal/config"
	"github.com/nifty-bytes/app-versions-controller/internal/models"
	"github.com/nifty-bytes/app-versions-controller/internal/repositories"
	"go.yaml.in/yaml/v4"
)

type memStore struct {
	mu   sync.Mutex
	apps map[string]*models.App
}

func newMemStore() *memStore { return &memStore{apps: map[string]*models.App{}} }

func (m *memStore) Get(_ context.Context, name string) (*models.App, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.apps[name]
	if !ok {
		return nil, repositories.ErrNotFound
	}
	// round-trip through YAML like the real store
	b, _ := yaml.Marshal(a)
	var c models.App
	_ = yaml.Unmarshal(b, &c)
	return &c, nil
}
func (m *memStore) Save(_ context.Context, a *models.App) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.apps[a.Name] = a
	return nil
}
func (m *memStore) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.apps, name)
	return nil
}
func (m *memStore) List(ctx context.Context) ([]*models.App, error) {
	m.mu.Lock()
	var names []string
	for n := range m.apps {
		names = append(names, n)
	}
	m.mu.Unlock()
	var out []*models.App
	for _, n := range names {
		a, _ := m.Get(ctx, n)
		out = append(out, a)
	}
	return out, nil
}

type fakeCM struct{ values string }

func (f *fakeCM) ApplyConfigMap(_ context.Context, _, _ string, _, data map[string]string) error {
	f.values = data["values.yaml"]
	return nil
}

type fakeRegistry map[string]bool

func (f fakeRegistry) TagExists(_ context.Context, image, tag string) (bool, error) {
	return f[image+":"+tag], nil
}

func testConfig() *config.Config {
	return &config.Config{
		Environment:   "development",
		Domain:        "example.com",
		DefaultLimits: config.Limits{MaxReplicas: 3, MaxCPU: "2", MaxMemory: "4Gi"},
	}
}

func newService(reg TagChecker) (*Apps, *memStore, *fakeCM) {
	st, cm := newMemStore(), &fakeCM{}
	return NewApps(testConfig(), st, cm, reg, nil, slog.New(slog.NewTextHandler(io.Discard, nil))), st, cm
}

var ci = models.Identity{Kind: "github", Repository: "nifty-bytes/authy", Subject: "nifty-bytes/authy", Ref: "refs/heads/main", SHA: "abc"}

func TestPutRegistersAndRenders(t *testing.T) {
	svc, _, cm := newService(nil)
	ctx := context.Background()
	_, err := svc.Put(ctx, ci, "authy", models.PutRequest{
		Tag:        "main-abc",
		Components: map[string]models.ComponentVersion{"web": {}, "manager": {Tag: "main-def"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]map[string]map[string]map[string]map[string]string
	if err := yaml.Unmarshal([]byte(cm.values), &got); err != nil {
		t.Fatal(err)
	}
	comps := got["apps"]["authy"]["components"]
	if comps["web"]["tag"] != "main-abc" || comps["manager"]["tag"] != "main-def" {
		t.Fatalf("rendered %s", cm.values)
	}

	other := ci
	other.Repository = "nifty-bytes/evil"
	if _, err := svc.Put(ctx, other, "authy", models.PutRequest{Tag: "x"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("other repo: err = %v", err)
	}
}

func TestPutNeedsComponentsForAppTag(t *testing.T) {
	svc, _, _ := newService(nil)
	var ve *ValidationError
	if _, err := svc.Put(context.Background(), ci, "authy", models.PutRequest{Tag: "v1"}); !errors.As(err, &ve) {
		t.Fatalf("err = %v", err)
	}
}

func TestLock(t *testing.T) {
	svc, _, _ := newService(nil)
	ctx := context.Background()
	if _, err := svc.Put(ctx, ci, "authy", models.PutRequest{Components: map[string]models.ComponentVersion{"web": {Tag: "v1"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetLock(ctx, ci, "authy", true, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-admin lock: %v", err)
	}
	admin := models.Identity{Kind: "kubernetes", Subject: "system:serviceaccount:ops:admin", Admin: true}
	if _, err := svc.SetLock(ctx, admin, "authy", true, "rollback"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Put(ctx, ci, "authy", models.PutRequest{Tag: "v2"}); !errors.Is(err, ErrLocked) {
		t.Fatalf("put while locked: %v", err)
	}
	if _, err := svc.SetLock(ctx, admin, "authy", false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Put(ctx, ci, "authy", models.PutRequest{Tag: "v2"}); err != nil {
		t.Fatalf("put after unlock: %v", err)
	}
}

func TestRegistryCheck(t *testing.T) {
	svc, _, _ := newService(fakeRegistry{"authy-web:v1": true})
	ctx := context.Background()
	req := models.PutRequest{Components: map[string]models.ComponentVersion{"web": {Tag: "v1"}}}
	if _, err := svc.Put(ctx, ci, "authy", req); err != nil {
		t.Fatal(err)
	}
	req.Components["web"] = models.ComponentVersion{Tag: "v2"}
	var ve *ValidationError
	if _, err := svc.Put(ctx, ci, "authy", req); !errors.As(err, &ve) {
		t.Fatalf("missing tag: err = %v", err)
	}
}

func TestBlueprintGuardrails(t *testing.T) {
	svc, _, cm := newService(nil)
	ctx := context.Background()
	bp := func(src string) map[string]any {
		var m map[string]any
		if err := yaml.Unmarshal([]byte(src), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	good := bp(`
namespace: somewhere-else
components:
  web:
    tag: ignored
    port: 8080
    replicas: 2
    resources:
      requests: {cpu: 100m, memory: 128Mi}
      limits: {memory: 1Gi}
    ingress:
      enabled: true
      host: api.authy.example.com
environments:
  development:
    components:
      web:
        replicas: 1
`)
	if _, err := svc.Put(ctx, ci, "authy", models.PutRequest{Tag: "v1", Blueprint: good}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"namespace: authy", "replicas: 1", "tag: v1", "host: api.authy.example.com"} {
		if !strings.Contains(cm.values, want) {
			t.Errorf("rendered values missing %q:\n%s", want, cm.values)
		}
	}
	if strings.Contains(cm.values, "ignored") || strings.Contains(cm.values, "environments") {
		t.Errorf("rendered values leak blueprint-only fields:\n%s", cm.values)
	}

	bad := bp(`
components:
  web:
    replicas: 10
    resources:
      limits: {cpu: "4", memory: 8Gi}
    ingress:
      host: authy.other.com
`)
	_, err := svc.Put(ctx, ci, "authy", models.PutRequest{Blueprint: bad})
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Problems) != 4 {
		t.Fatalf("err = %v", err)
	}
}

func TestImageRegistry(t *testing.T) {
	cfg := testConfig()
	cfg.ImageRegistry = "zot.zot.svc.cluster.local:5000"
	cm := &fakeCM{}
	svc := NewApps(cfg, newMemStore(), cm, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var bp map[string]any
	if err := yaml.Unmarshal([]byte(`
imageRegistry: evil.example.com
components:
  web:
    imageRegistry: evil.example.com
    imageName: main-container-registry/authy
`), &bp); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Put(context.Background(), ci, "authy", models.PutRequest{Tag: "v1", Blueprint: bp}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cm.values, "imageRegistry: zot.zot.svc.cluster.local:5000") {
		t.Errorf("rendered values missing the configured registry:\n%s", cm.values)
	}
	if strings.Contains(cm.values, "evil") {
		t.Errorf("blueprint chose its own registry:\n%s", cm.values)
	}
}

func TestParseQuantity(t *testing.T) {
	cases := map[any]float64{"100m": 0.1, "2": 2, "128Mi": 128 << 20, "1G": 1e9, 3: 3, 0.5: 0.5}
	for in, want := range cases {
		got, err := parseQuantity(in)
		if err != nil || got != want {
			t.Errorf("parseQuantity(%v) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseQuantity("lots"); err == nil {
		t.Error("parseQuantity(lots) succeeded")
	}
}

func TestAppVersions(t *testing.T) {
	apps := []*models.App{
		{Name: "a", Tag: "1.0.0"},
		{Name: "b", Tag: "2.0.0", Locked: true, Components: map[string]models.ComponentVersion{"api": {Tag: "2.1.0"}, "web": {}}},
		{Name: "c"},
	}
	got := appVersions(apps)
	want := []string{"a/default=1.0.0 false", "b/api=2.1.0 true", "b/web=2.0.0 true"}
	if len(got) != len(want) {
		t.Fatalf("got %d versions, want %d: %+v", len(got), len(want), got)
	}
	for i, v := range got {
		if s := fmt.Sprintf("%s/%s=%s %t", v.App, v.Component, v.Tag, v.Locked); s != want[i] {
			t.Errorf("version %d = %q, want %q", i, s, want[i])
		}
	}
}

func TestIngressAccess(t *testing.T) {
	check := func(src string) []string {
		t.Helper()
		var bp map[string]any
		if err := yaml.Unmarshal([]byte(src), &bp); err != nil {
			t.Fatal(err)
		}
		err := CheckGuardrails("authy", bp, "example.com", testConfig().LimitsFor("authy"))
		var ve *ValidationError
		if err == nil {
			return nil
		}
		if !errors.As(err, &ve) {
			t.Fatalf("err = %v", err)
		}
		return ve.Problems
	}
	ok := []string{
		`components: {web: {ingress: {enabled: true}}}`,
		`components: {web: {ingress: {enabled: true, access: public}}}`,
		`components: {web: {ingress: {enabled: true, host: authy.example.com}}}`,
		`components: {web: {ingress: {enabled: true, host: authy-internal.example.com, access: protected}}}`,
		`components: {web: {ingress: {enabled: true, host: api.authy.example.com, access: public}}}`,
		`components: {web: {ingress: {enabled: true}}, api: {ingress: {enabled: true, host: authy-internal.example.com}}}`,
	}
	for _, src := range ok {
		if p := check(src); p != nil {
			t.Errorf("%s: unexpected problems %v", src, p)
		}
	}
	bad := []string{
		`components: {web: {ingress: {enabled: true, access: secret}}}`,
		`components: {web: {ingress: {enabled: true, host: authy.example.com, access: protected}}}`,
		`components: {web: {ingress: {enabled: true, host: authy-internal.example.com, access: public}}}`,
		`components: {web: {ingress: {enabled: true, host: authy-admin.example.com}}}`,
		`components: {web: {ingress: {enabled: true}}, api: {ingress: {enabled: true}}}`,
	}
	for _, src := range bad {
		if p := check(src); len(p) != 1 {
			t.Errorf("%s: problems %v, want exactly one", src, p)
		}
	}
}

func TestIngressExtraDomains(t *testing.T) {
	cfg := testConfig()
	cfg.AppLimits = map[string]config.Limits{"nemplan": {Domains: []string{" NemPlan.com. "}}}
	check := func(app, src string) []string {
		t.Helper()
		var bp map[string]any
		if err := yaml.Unmarshal([]byte(src), &bp); err != nil {
			t.Fatal(err)
		}
		var ve *ValidationError
		if err := CheckGuardrails(app, bp, "example.com", cfg.LimitsFor(app)); err != nil {
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v", err)
			}
			return ve.Problems
		}
		return nil
	}
	for _, src := range []string{
		`components: {web: {ingress: {enabled: true, host: nemplan.com, access: public}}}`,
		`components: {web: {ingress: {enabled: true, host: app.nemplan.com}}}`,
		`components: {web: {ingress: {enabled: true, host: nemplan.example.com}}}`,
		`components: {web: {ingress: {enabled: true, host: admin-internal.nemplan.com, access: protected}}}`,
		`components: {web: {ingress: {enabled: true, host: admin-internal.nemplan.com}}}`,
		`components: {web: {ingress: {enabled: true, host: auth.nemplan.com, access: public}}}`,
	} {
		if p := check("nemplan", src); p != nil {
			t.Errorf("%s: unexpected problems %v", src, p)
		}
	}
	for _, tc := range []struct{ app, src string }{
		{"nemplan", `components: {web: {ingress: {enabled: true, host: nemplan.com, access: protected}}}`},
		{"nemplan", `components: {web: {ingress: {enabled: true, host: admin-internal.nemplan.com, access: public}}}`},
		{"nemplan", `components: {web: {ingress: {enabled: true, host: auth.nemplan.com, access: protected}}}`},
		{"authy", `components: {web: {ingress: {enabled: true, host: nemplan.com}}}`},
	} {
		app, src := tc.app, tc.src
		if p := check(app, src); len(p) != 1 {
			t.Errorf("%s %s: problems %v, want exactly one", app, src, p)
		}
	}
	if p := check("nemplan", `components: {web: {ingress: {enabled: true, host: evilnemplan.com}}}`); len(p) != 1 || !strings.Contains(p[0], "or be under nemplan.com") {
		t.Errorf("evilnemplan.com: %v", p)
	}
}
