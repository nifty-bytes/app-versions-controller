// Package repositories persists apps in the S3 bucket.
package repositories

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nifty-bytes/app-versions-controller/internal/models"
	"github.com/nifty-bytes/app-versions-controller/internal/s3"
	"go.yaml.in/yaml/v4"
)

// ErrNotFound is returned when an app does not exist.
var ErrNotFound = errors.New("app not found")

// ObjectStore is the subset of the S3 client the repository needs.
type ObjectStore interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, body []byte, contentType string) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]string, error)
}

// Apps stores one YAML object per app under prefix.
type Apps struct {
	store  ObjectStore
	prefix string
}

// NewApps returns an app repository.
func NewApps(store ObjectStore, prefix string) *Apps {
	return &Apps{store: store, prefix: prefix}
}

func (r *Apps) key(name string) string { return r.prefix + name + ".yaml" }

// Get loads one app.
func (r *Apps) Get(ctx context.Context, name string) (*models.App, error) {
	b, err := r.store.Get(ctx, r.key(name))
	if errors.Is(err, s3.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var a models.App
	if err := yaml.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("decode %s: %w", r.key(name), err)
	}
	a.Name = name
	return &a, nil
}

// Save writes one app.
func (r *Apps) Save(ctx context.Context, a *models.App) error {
	b, err := yaml.Marshal(a)
	if err != nil {
		return err
	}
	return r.store.Put(ctx, r.key(a.Name), b, "application/yaml")
}

// Delete removes one app.
func (r *Apps) Delete(ctx context.Context, name string) error {
	return r.store.Delete(ctx, r.key(name))
}

// List loads every app, sorted by name.
func (r *Apps) List(ctx context.Context) ([]*models.App, error) {
	keys, err := r.store.List(ctx, r.prefix)
	if err != nil {
		return nil, err
	}
	var apps []*models.App
	for _, k := range keys {
		name, ok := strings.CutSuffix(strings.TrimPrefix(k, r.prefix), ".yaml")
		if !ok || name == "" || strings.Contains(name, "/") {
			continue
		}
		a, err := r.Get(ctx, name)
		if errors.Is(err, ErrNotFound) {
			continue // deleted between list and get
		}
		if err != nil {
			return nil, err
		}
		apps = append(apps, a)
	}
	return apps, nil
}
