// Package metrics holds the controller's domain metrics. They are created on the
// global meter provider, so they are no-ops when telemetry is disabled.
package metrics

import (
	"context"
	"sync"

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
	renderDuration metric.Float64Histogram

	mu           sync.Mutex
	apps         int64
	locked       int64
	lastRenderOK int64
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
		instance.renderDuration, _ = m.Float64Histogram("avc.render.duration",
			metric.WithUnit("s"),
			metric.WithDescription("Time to render and apply the ConfigMap."))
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
