package services

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nifty-bytes/app-versions-controller/internal/models"
)

// fakeSecrets stores Secrets by namespace/name. A namespace must be opened first.
type fakeSecrets struct {
	open    map[string]bool
	secrets map[string]*models.Secret
}

func (f *fakeSecrets) GetSecret(_ context.Context, ns, name string) (*models.Secret, error) {
	if !f.open[ns] {
		return nil, models.ErrSecretAccess
	}
	return f.secrets[ns+"/"+name], nil
}
func (f *fakeSecrets) CreateSecret(_ context.Context, ns, name string, s models.Secret) error {
	f.secrets[ns+"/"+name] = &s
	return nil
}
func (f *fakeSecrets) UpdateSecret(_ context.Context, ns, name string, s models.Secret) error {
	cur := f.secrets[ns+"/"+name]
	for k, v := range s.Annotations {
		if cur.Annotations[k] = v; v == "" {
			delete(cur.Annotations, k)
		}
	}
	maps.Copy(cur.Data, s.Data)
	return nil
}

func blueprintWithSecrets(secrets map[string]any) map[string]any {
	return map[string]any{"secrets": secrets, "components": map[string]any{"web": map[string]any{}}}
}

func TestReconcileSecrets(t *testing.T) {
	ctx := context.Background()
	st := newMemStore()
	fs := &fakeSecrets{open: map[string]bool{}, secrets: map[string]*models.Secret{}}
	svc := NewApps(testConfig(), st, &fakeCM{}, nil, fs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	app := &models.App{Name: "shop", Blueprint: blueprintWithSecrets(map[string]any{
		"admin":  map[string]any{"rotateEvery": "30d"},
		"cookie": map[string]any{"rotateEvery": "999d", "keys": []any{"key"}},
	})}
	_ = st.Save(ctx, app)

	if !svc.ReconcileSecrets(ctx) || len(fs.secrets) != 0 {
		t.Fatal("should wait for the namespace")
	}
	fs.open["shop"] = true
	if svc.ReconcileSecrets(ctx) {
		t.Fatal("should be done")
	}
	admin, cookie := fs.secrets["shop/admin-generated"], fs.secrets["shop/cookie-generated"]
	if admin == nil || cookie == nil || len(admin.Data["password"]) != 40 || len(cookie.Data["key"]) != 40 {
		t.Fatalf("not created: %v", fs.secrets)
	}
	first, firstCookie := string(admin.Data["password"]), string(cookie.Data["key"])
	step := func(d time.Duration, wantRotated bool, why string) {
		t.Helper()
		now = now.Add(d)
		before := string(admin.Data["password"])
		svc.ReconcileSecrets(ctx)
		if got := string(admin.Data["password"]) != before; got != wantRotated {
			t.Fatalf("%s: rotated = %v", why, got)
		}
	}
	step(29*24*time.Hour, false, "not due")
	app.Locked = true
	step(24*time.Hour, false, "due but locked")
	app.Locked = false
	step(0, true, "due")
	step(time.Hour, false, "just rotated")
	admin.Annotations[annotationRotate] = "true"
	step(time.Hour, true, "asked by hand")
	step(time.Hour, false, "asked once")
	delete(admin.Annotations, annotationRotatedAt)
	step(time.Hour, false, "annotation lost")
	step(30*24*time.Hour, true, "due after the lost annotation")
	if string(admin.Data["password"]) == first || string(cookie.Data["key"]) != firstCookie {
		t.Fatal("wrong secret rotated")
	}

	// A new key is added without touching the others.
	app.Blueprint["secrets"].(map[string]any)["cookie"].(map[string]any)["keys"] = []any{"key", "salt"}
	svc.ReconcileSecrets(ctx)
	if string(cookie.Data["key"]) != firstCookie || len(cookie.Data["salt"]) != 40 {
		t.Fatal("adding a key went wrong")
	}

	// Somebody else's Secret is left alone.
	cookie.Labels = nil
	delete(cookie.Data, "salt")
	svc.ReconcileSecrets(ctx)
	if _, ok := cookie.Data["salt"]; ok {
		t.Fatal("changed a secret it does not manage")
	}

	// Nothing is deleted with its declaration.
	delete(app.Blueprint, "secrets")
	svc.ReconcileSecrets(ctx)
	if len(fs.secrets) != 2 {
		t.Fatal("deleted a secret")
	}
}

func TestSecretsGuardrails(t *testing.T) {
	ref := func(name, key string) map[string]any {
		return map[string]any{"env": []any{map[string]any{"name": "X", "valueFrom": map[string]any{
			"secretKeyRef": map[string]any{"name": name, "key": key}}}}}
	}
	ok := map[string]any{"admin": map[string]any{"rotateEvery": "30d"}}
	for name, tc := range map[string]struct {
		secrets any
		web     map[string]any
		want    string
	}{
		"valid":             {ok, ref("admin-generated", "password"), ""},
		"other secret":      {nil, ref("valkey-credentials", "password"), ""},
		"undeclared":        {ok, ref("amdin-generated", "password"), "does not declare"},
		"undeclared key":    {ok, ref("admin-generated", "token"), "does not declare"},
		"undeclared in car": {ok, map[string]any{"sidecars": []any{ref("x-generated", "password")}}, "sidecars[0]"},
		"no rotateEvery":    {map[string]any{"a": map[string]any{}}, nil, "rotateEvery"},
		"bad rotateEvery":   {map[string]any{"a": map[string]any{"rotateEvery": "1h"}}, nil, "rotateEvery"},
		"never":             {map[string]any{"a": map[string]any{"rotateEvery": "never"}}, nil, "rotateEvery"},
		"bad name":          {map[string]any{"A_b": map[string]any{"rotateEvery": "30d"}}, nil, "DNS label"},
		"no keys":           {map[string]any{"a": map[string]any{"rotateEvery": "30d", "keys": []any{}}}, nil, "at least one key"},
		"bad key":           {map[string]any{"a": map[string]any{"rotateEvery": "30d", "keys": []any{"a b"}}}, nil, "not a valid key"},
		"unknown field":     {map[string]any{"a": map[string]any{"rotateEvery": "30d", "value": "x"}}, nil, "not a known field"},
		"not a map":         {[]any{"a"}, nil, "must be a map"},
	} {
		t.Run(name, func(t *testing.T) {
			bp := map[string]any{"components": map[string]any{"web": tc.web}}
			if tc.web == nil {
				bp["components"] = map[string]any{}
			}
			if tc.secrets != nil {
				bp["secrets"] = tc.secrets
			}
			err := CheckGuardrails("shop", bp, "example.com", testConfig().DefaultLimits)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
