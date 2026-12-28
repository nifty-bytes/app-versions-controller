// Package metrics holds the controller's domain metrics. They are created on the
// global meter provider, so they are no-ops when telemetry is disabled.
package metrics

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const scope = "github.com/nifty-bytes/app-versions-controller"

// Metrics are the controller's domain instruments.
type Metrics struct {
	writes         metric.Int64Counter
	authFailures   metric.Int64Counter
	registryChecks metric.Int64Counter
	renders        metric.Int64Counter
	secrets        metric.Int64Counter
	renderDuration metric.Float64Histogram

	mu           sync.Mutex
	apps         int64
	locked       int64
	lastRenderOK int64
	versions     []AppVersion
}

// AppVersion is one component's deployed tag, as the last render or sync saw it.
type AppVersion struct {
	App       string
	Component string
	Tag       string
	Locked    bool
	UpdatedAt time.Time
}

var (
	instance *Metrics
	once     sync.Once
)

// Get returns the process-wide metrics, creating the instruments on first use.
// Call it after the meter provider is installed.
func Get() *Metrics {
	once.Do(func() {
		m := otel.Meter(scope)
		instance = &Metrics{}
		instance.writes, _ = m.Int64Counter("avc.app.writes",
			metric.WithDescription("App write requests by operation and result."))
		instance.authFailures, _ = m.Int64Counter("avc.auth.failures",
			metric.WithDescription("Rejected API authentications by reason."))
		instance.registryChecks, _ = m.Int64Counter("avc.registry.checks",
			metric.WithDescription("Image tag existence checks by result."))
		instance.renders, _ = m.Int64Counter("avc.render.total",
			metric.WithDescription("ConfigMap renders by trigger and result."))
		instance.secrets, _ = m.Int64Counter("avc.secrets",
			metric.WithDescription("Work on generated Secrets by app, secret and result."))
		instance.renderDuration, _ = m.Float64Histogram("avc.render.duration",
			metric.WithUnit("s"),
			metric.WithDescription("Time to render and apply the ConfigMap."),
			// Renders take milliseconds to a few seconds; the SDK defaults start at 5s.
			metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10))
		_, _ = m.Int64ObservableGauge("avc.apps",
			metric.WithDescription("Apps stored in the bucket, by lock state."),
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
				instance.mu.Lock()
				defer instance.mu.Unlock()
				o.Observe(instance.apps-instance.locked, metric.WithAttributes(attribute.Bool("locked", false)))
				o.Observe(instance.locked, metric.WithAttributes(attribute.Bool("locked", true)))
				return nil
			}))
		_, _ = m.Int64ObservableGauge("avc.render.last_success",
			metric.WithDescription("1 if the last render succeeded, else 0."),
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
				instance.mu.Lock()
				defer instance.mu.Unlock()
				o.Observe(instance.lastRenderOK)
				return nil
			}))
		_, _ = m.Int64ObservableGauge("avc.app.version",
			metric.WithDescription("1 per app component, carrying its deployed tag and lock state."),
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
				instance.mu.Lock()
				defer instance.mu.Unlock()
				for _, v := range instance.versions {
					o.Observe(1, metric.WithAttributes(
						attribute.String("app", v.App),
						attribute.String("component", v.Component),
						attribute.String("tag", v.Tag),
						attribute.Bool("locked", v.Locked),
					))
				}
				return nil
			}))
		_, _ = m.Float64ObservableGauge("avc.app.update.age",
			metric.WithUnit("s"),
			metric.WithDescription("Seconds since each app's version or blueprint was last written."),
			metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
				instance.mu.Lock()
				defer instance.mu.Unlock()
				seen := map[string]bool{}
				for _, v := range instance.versions {
					if seen[v.App] || v.UpdatedAt.IsZero() {
						continue
					}
					seen[v.App] = true
					o.Observe(time.Since(v.UpdatedAt).Seconds(), metric.WithAttributes(attribute.String("app", v.App)))
				}
				return nil
			}))
	})
	return instance
}

// Write records an app write. op is put, delete, lock or unlock; result is ok or a short reason.
func (m *Metrics) Write(ctx context.Context, op, app, result string) {
	m.writes.Add(ctx, 1, metric.WithAttributes(
		attribute.String("operation", op),
		attribute.String("app", app),
		attribute.String("result", result),
	))
}

// AuthFailure records a rejected authentication.
func (m *Metrics) AuthFailure(ctx context.Context, reason string) {
	m.authFailures.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}

// RegistryCheck records a tag existence check; result is found, missing or error.
func (m *Metrics) RegistryCheck(ctx context.Context, result string) {
	m.registryChecks.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

// Secret records work on a generated Secret; result is created, completed, rotated, waiting or error.
func (m *Metrics) Secret(ctx context.Context, app, secret, result string) {
	m.secrets.Add(ctx, 1, metric.WithAttributes(
		attribute.String("app", app),
		attribute.String("secret", secret),
		attribute.String("result", result),
	))
}

// Render records a render run.
func (m *Metrics) Render(ctx context.Context, trigger string, seconds float64, err error) {
	result := "ok"
	if err != nil {
		result = "error"
	}
	attrs := metric.WithAttributes(attribute.String("trigger", trigger), attribute.String("result", result))
	m.renders.Add(ctx, 1, attrs)
	m.renderDuration.Record(ctx, seconds, attrs)
	m.mu.Lock()
	if err == nil {
		m.lastRenderOK = 1
	} else {
		m.lastRenderOK = 0
	}
	m.mu.Unlock()
}

// SetApps updates the app count gauges.
func (m *Metrics) SetApps(total, locked int) {
	m.mu.Lock()
	m.apps, m.locked = int64(total), int64(locked)
	m.mu.Unlock()
}

// SetVersions replaces the per-component version gauges.
func (m *Metrics) SetVersions(versions []AppVersion) {
	m.mu.Lock()
	m.versions = versions
	m.mu.Unlock()
}
