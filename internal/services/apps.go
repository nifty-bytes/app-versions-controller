// Package services holds the controller's business logic.
package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nifty-bytes/app-versions-controller/internal/config"
	"github.com/nifty-bytes/app-versions-controller/internal/metrics"
	"github.com/nifty-bytes/app-versions-controller/internal/models"
	"github.com/nifty-bytes/app-versions-controller/internal/repositories"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Errors mapped to HTTP status codes by the controllers.
var (
	ErrNotFound  = repositories.ErrNotFound
	ErrForbidden = errors.New("forbidden")
	ErrLocked    = errors.New("app is locked")
)

// AppStore persists apps.
type AppStore interface {
	Get(ctx context.Context, name string) (*models.App, error)
	Save(ctx context.Context, a *models.App) error
	Delete(ctx context.Context, name string) error
	List(ctx context.Context) ([]*models.App, error)
}

// ConfigMapWriter applies the rendered ConfigMap.
type ConfigMapWriter interface {
	ApplyConfigMap(ctx context.Context, namespace, name string, labels, data map[string]string) error
}

// TagChecker checks that an image tag exists. Nil disables the check.
type TagChecker interface {
	TagExists(ctx context.Context, image, tag string) (bool, error)
}

// Apps implements the API operations.
type Apps struct {
	cfg      *config.Config
	store    AppStore
	cm       ConfigMapWriter
	registry TagChecker
	secrets  SecretWriter
	log      *slog.Logger
	tracer   trace.Tracer
	metrics  *metrics.Metrics
	now      func() time.Time

	// writeMu serialises writes. The controller runs as a single replica, so
	// this is enough to make read-modify-write on an app object safe.
	writeMu sync.Mutex
	// renderMu serialises renders; lastRender skips no-op applies.
	renderMu   sync.Mutex
	lastRender []byte
	// secretsKick wakes RunSecrets after a write.
	secretsKick chan struct{}
}

// NewApps builds the service. registry and secrets may be nil.
func NewApps(cfg *config.Config, store AppStore, cm ConfigMapWriter, registry TagChecker, secrets SecretWriter, log *slog.Logger) *Apps {
	return &Apps{
		cfg: cfg, store: store, cm: cm, registry: registry, secrets: secrets, log: log,
		tracer:  otel.Tracer("github.com/nifty-bytes/app-versions-controller/services"),
		metrics: metrics.Get(),
		now:     time.Now,

		secretsKick: make(chan struct{}, 1),
	}
}

// ValidAppName reports whether name can be used as an app (and namespace) name.
func ValidAppName(name string) bool { return dnsLabel.MatchString(name) }

// List returns all apps.
func (s *Apps) List(ctx context.Context) ([]*models.App, error) {
	return s.store.List(ctx)
}

// Get returns one app.
func (s *Apps) Get(ctx context.Context, name string) (*models.App, error) {
	return s.store.Get(ctx, name)
}

// Put upserts tags and/or the blueprint of an app on behalf of a CI identity.
func (s *Apps) Put(ctx context.Context, id models.Identity, name string, req models.PutRequest) (*models.App, error) {
	ctx, span := s.tracer.Start(ctx, "apps.Put", trace.WithAttributes(attribute.String("app", name)))
	defer span.End()

	a, err := s.put(ctx, id, name, req)
	result := "ok"
	if err != nil {
		result = errorReason(err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	s.metrics.Write(ctx, "put", name, result)
	return a, err
}

func (s *Apps) put(ctx context.Context, id models.Identity, name string, req models.PutRequest) (*models.App, error) {
	if err := validatePut(req); err != nil {
		return nil, err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	a, err := s.store.Get(ctx, name)
	isNew := errors.Is(err, repositories.ErrNotFound)
	if err != nil && !isNew {
		return nil, err
	}
	if isNew {
		if id.Kind != "github" {
			return nil, fmt.Errorf("%w: the first write must come from the app's GitHub repository", ErrForbidden)
		}
		a = &models.App{Name: name, Repository: id.Repository}
	}
	if !id.Admin && !strings.EqualFold(a.Repository, id.Repository) {
		return nil, fmt.Errorf("%w: app %q is registered to %s, not %s", ErrForbidden, name, a.Repository, id.Repository)
	}
	if a.Locked {
		return nil, fmt.Errorf("%w by %s: %s", ErrLocked, a.LockedBy, a.LockReason)
	}

	before := map[string]string{}
	for _, c := range ComponentNames(a) {
		before[c] = ComponentTag(a, c)
	}

	if req.Tag != "" {
		a.Tag = req.Tag
	}
	if len(req.Components) > 0 && a.Components == nil {
		a.Components = map[string]models.ComponentVersion{}
	}
	for c, v := range req.Components {
		cur := a.Components[c]
		if v.Tag != "" {
			cur.Tag = v.Tag
		}
		if v.Image != "" {
			cur.Image = v.Image
		}
		a.Components[c] = cur
	}
	if req.Blueprint != nil {
		a.Blueprint = req.Blueprint
	}

	if a.Tag != "" && len(ComponentNames(a)) == 0 {
		return nil, &ValidationError{Problems: []string{
			"the app has no known components: list them under components (an empty entry is enough) or send a blueprint",
		}}
	}
	if a.Blueprint != nil {
		eff := EffectiveBlueprint(name, a.Blueprint, s.cfg.Environment)
		if err := CheckGuardrails(name, eff, s.cfg.Domain, s.cfg.LimitsFor(name)); err != nil {
			return nil, err
		}
	}
	if err := s.checkTags(ctx, a, before); err != nil {
		return nil, err
	}

	a.UpdatedAt = s.now().UTC()
	a.UpdatedBy = id.String()
	a.Revision = id.SHA
	if err := s.store.Save(ctx, a); err != nil {
		return nil, err
	}
	s.log.InfoContext(ctx, "app updated", "app", name, "by", a.UpdatedBy, "revision", a.Revision)
	s.renderAfterWrite(ctx)
	select {
	case s.secretsKick <- struct{}{}:
	default: // already due
	}
	return a, nil
}

// checkTags verifies that every changed component tag exists in the registry.
func (s *Apps) checkTags(ctx context.Context, a *models.App, before map[string]string) error {
	if s.registry == nil {
		return nil
	}
	var problems []string
	for _, c := range ComponentNames(a) {
		tag := ComponentTag(a, c)
		if tag == "" || before[c] == tag {
			continue
		}
		image := imageFor(a, c)
		ok, err := s.registry.TagExists(ctx, image, tag)
		switch {
		case err != nil:
			s.metrics.RegistryCheck(ctx, "error")
			return fmt.Errorf("checking %s:%s: %w", image, tag, err)
		case !ok:
			s.metrics.RegistryCheck(ctx, "missing")
			problems = append(problems, fmt.Sprintf("image %s:%s for component %s does not exist in the registry", image, tag, c))
		default:
			s.metrics.RegistryCheck(ctx, "found")
		}
	}
	if len(problems) > 0 {
		return &ValidationError{Problems: problems}
	}
	return nil
}

func imageFor(a *models.App, component string) string {
	if c, ok := a.Components[component]; ok && c.Image != "" {
		return c.Image
	}
	if comps, ok := a.Blueprint["components"].(map[string]any); ok {
		if c, ok := comps[component].(map[string]any); ok {
			if img, ok := c["imageName"].(string); ok && img != "" {
				return img
			}
		}
	}
	return a.Name + "-" + component
}

// SetLock locks or unlocks an app (admin only).
func (s *Apps) SetLock(ctx context.Context, id models.Identity, name string, locked bool, reason string) (*models.App, error) {
	op := "unlock"
	if locked {
		op = "lock"
	}
	ctx, span := s.tracer.Start(ctx, "apps."+op, trace.WithAttributes(attribute.String("app", name)))
	defer span.End()

	a, err := func() (*models.App, error) {
		if !id.Admin {
			return nil, fmt.Errorf("%w: %s needs an admin identity", ErrForbidden, op)
		}
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		a, err := s.store.Get(ctx, name)
		if err != nil {
			return nil, err
		}
		a.Locked = locked
		if locked {
			now := s.now().UTC()
			a.LockedBy, a.LockedAt, a.LockReason = id.String(), &now, reason
		} else {
			a.LockedBy, a.LockedAt, a.LockReason = "", nil, ""
		}
		if err := s.store.Save(ctx, a); err != nil {
			return nil, err
		}
		s.log.InfoContext(ctx, "app "+op+"ed", "app", name, "by", id.String(), "reason", reason)
		return a, nil
	}()
	result := "ok"
	if err != nil {
		result = errorReason(err)
		span.SetStatus(codes.Error, err.Error())
	}
	s.metrics.Write(ctx, op, name, result)
	if err == nil {
		s.refreshAppGauges(ctx)
	}
	return a, err
}

// Delete removes an app (admin only) and re-renders.
func (s *Apps) Delete(ctx context.Context, id models.Identity, name string) error {
	ctx, span := s.tracer.Start(ctx, "apps.Delete", trace.WithAttributes(attribute.String("app", name)))
	defer span.End()

	err := func() error {
		if !id.Admin {
			return fmt.Errorf("%w: delete needs an admin identity", ErrForbidden)
		}
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		if _, err := s.store.Get(ctx, name); err != nil {
			return err
		}
		if err := s.store.Delete(ctx, name); err != nil {
			return err
		}
		s.log.InfoContext(ctx, "app deleted", "app", name, "by", id.String())
		s.renderAfterWrite(ctx)
		return nil
	}()
	result := "ok"
	if err != nil {
		result = errorReason(err)
		span.SetStatus(codes.Error, err.Error())
	}
	s.metrics.Write(ctx, "delete", name, result)
	return err
}

// renderAfterWrite renders after a successful write. A failed render does not
// fail the write: the object is stored, and the periodic sync will retry.
func (s *Apps) renderAfterWrite(ctx context.Context) {
	if err := s.Render(ctx, "write"); err != nil {
		s.log.ErrorContext(ctx, "render after write failed; will retry on next sync", "err", err)
	}
}

// Render rebuilds the ConfigMap from the bucket. trigger is write, sync, api or startup.
func (s *Apps) Render(ctx context.Context, trigger string) (err error) {
	ctx, span := s.tracer.Start(ctx, "apps.Render", trace.WithAttributes(attribute.String("trigger", trigger)))
	defer span.End()
	start := time.Now()
	defer func() {
		s.metrics.Render(ctx, trigger, time.Since(start).Seconds(), err)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
	}()

	s.renderMu.Lock()
	defer s.renderMu.Unlock()

	apps, err := s.store.List(ctx)
	if err != nil {
		return fmt.Errorf("list apps: %w", err)
	}
	s.setAppGauges(apps)
	values, err := RenderValues(apps, s.cfg.Environment, s.cfg.ImageRegistry)
	if err != nil {
		return fmt.Errorf("render values: %w", err)
	}
	span.SetAttributes(attribute.Int("apps", len(apps)))
	if bytes.Equal(values, s.lastRender) && trigger != "api" {
		span.SetAttributes(attribute.Bool("unchanged", true))
		return nil
	}
	labels := map[string]string{"app.kubernetes.io/managed-by": "app-versions-controller"}
	if err := s.cm.ApplyConfigMap(ctx, s.cfg.ConfigMapNamespace, s.cfg.ConfigMapName, labels,
		map[string]string{"values.yaml": string(values)}); err != nil {
		return fmt.Errorf("apply configmap: %w", err)
	}
	s.lastRender = values
	s.log.InfoContext(ctx, "configmap rendered", "trigger", trigger, "apps", len(apps),
		"configmap", s.cfg.ConfigMapNamespace+"/"+s.cfg.ConfigMapName)
	return nil
}

func (s *Apps) refreshAppGauges(ctx context.Context) {
	if apps, err := s.store.List(ctx); err == nil {
		s.setAppGauges(apps)
	}
}

func (s *Apps) setAppGauges(apps []*models.App) {
	locked := 0
	for _, a := range apps {
		if a.Locked {
			locked++
		}
	}
	s.metrics.SetApps(len(apps), locked)
	s.metrics.SetVersions(appVersions(apps))
}

// appVersions lists every component's effective tag for the version gauges.
// An app without components is reported as one "default" component.
func appVersions(apps []*models.App) []metrics.AppVersion {
	var out []metrics.AppVersion
	for _, a := range apps {
		names := ComponentNames(a)
		if len(names) == 0 {
			names = []string{"default"}
		}
		for _, n := range names {
			tag := ComponentTag(a, n)
			if tag == "" {
				continue
			}
			out = append(out, metrics.AppVersion{App: a.Name, Component: n, Tag: tag, Locked: a.Locked, UpdatedAt: a.UpdatedAt})
		}
	}
	return out
}

func validatePut(req models.PutRequest) error {
	var problems []string
	if req.Tag == "" && len(req.Components) == 0 && req.Blueprint == nil {
		problems = append(problems, "send at least one of tag, components or blueprint")
	}
	if req.Tag != "" && !tagPattern.MatchString(req.Tag) {
		problems = append(problems, fmt.Sprintf("tag %q is not a valid image tag", req.Tag))
	}
	for name, c := range req.Components {
		if !dnsLabel.MatchString(name) {
			problems = append(problems, fmt.Sprintf("component name %q is not a valid DNS label", name))
		}
		if c.Tag != "" && !tagPattern.MatchString(c.Tag) {
			problems = append(problems, fmt.Sprintf("components.%s.tag %q is not a valid image tag", name, c.Tag))
		}
		if c.Image != "" && !imagePattern.MatchString(c.Image) {
			problems = append(problems, fmt.Sprintf("components.%s.image %q is not a valid image repository", name, c.Image))
		}
	}
	if len(problems) > 0 {
		return &ValidationError{Problems: problems}
	}
	return nil
}

func errorReason(err error) string {
	var ve *ValidationError
	switch {
	case errors.As(err, &ve):
		return "invalid"
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	case errors.Is(err, ErrLocked):
		return "locked"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	default:
		return "error"
	}
}
