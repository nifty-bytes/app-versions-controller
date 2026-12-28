package kube

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/nifty-bytes/app-versions-controller/internal/models"
)

func TestSecrets(t *testing.T) {
	status, reply := http.StatusOK, `{}`
	var got struct {
		method, path, contentType string
		body                      map[string]any
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path, got.contentType, got.body = r.Method, r.URL.Path, r.Header.Get("Content-Type"), nil
		_ = json.NewDecoder(r.Body).Decode(&got.body)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	defer srv.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, ctx := &Client{base: srv.URL, tokenFile: token, http: srv.Client()}, context.Background()

	reply = `{"metadata":{"resourceVersion":"7","annotations":{"a":"b"}},"data":{"password":"aGk="}}`
	s, err := c.GetSecret(ctx, "shop", "admin-generated")
	if err != nil || s.ResourceVersion != "7" || s.Annotations["a"] != "b" || string(s.Data["password"]) != "hi" {
		t.Fatalf("get: %+v, %v", s, err)
	}

	err = c.UpdateSecret(ctx, "shop", "admin-generated", models.Secret{ResourceVersion: "7",
		Annotations: map[string]string{"set": "x", "gone": ""}, Data: map[string][]byte{"password": []byte("hi")}})
	meta, _ := got.body["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	gone, sent := ann["gone"]
	if err != nil || got.method != "PATCH" || got.contentType != "application/merge-patch+json" ||
		got.path != "/api/v1/namespaces/shop/secrets/admin-generated" || meta["resourceVersion"] != "7" ||
		ann["set"] != "x" || !sent || gone != nil {
		t.Fatalf("update: %+v, %v", got, err)
	}

	status = http.StatusNotFound
	if s, err := c.GetSecret(ctx, "shop", "x"); s != nil || err != nil {
		t.Fatalf("missing secret: %v, %v", s, err)
	}
	if err := c.CreateSecret(ctx, "shop", "x", models.Secret{}); !errors.Is(err, models.ErrSecretAccess) {
		t.Fatalf("missing namespace: %v", err)
	}
	status = http.StatusForbidden
	if _, err := c.GetSecret(ctx, "shop", "x"); !errors.Is(err, models.ErrSecretAccess) {
		t.Fatalf("no rights: %v", err)
	}
}
