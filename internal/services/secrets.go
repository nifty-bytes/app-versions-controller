package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nifty-bytes/app-versions-controller/internal/models"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// A blueprint can declare Secrets for the controller to generate and rotate:
//
//	secrets:
//	  super-admin:            # Secret super-admin-generated
//	    keys: [password]      # default
//	    rotateEvery: 30d      # required
//
// The values exist only in the cluster: never in the bucket, the API or the logs.
// A rebuilt cluster gets new ones. So every Secret has to rotate: a value that
// can't be replaced, such as an encryption key, must live where it is backed up.
const (
	// SecretSuffix ends the name of every generated Secret, so one can't clash
	// with a Secret from somewhere else.
	SecretSuffix = "-generated"

	labelManagedBy = "app.kubernetes.io/managed-by"
	managerName    = "app-versions-controller"
	// annotationRotatedAt is when all values were last replaced.
	annotationRotatedAt = "app-versions-controller/rotated-at"
	// annotationRotate set to "true" by hand asks for new values now.
	annotationRotate = "app-versions-controller/rotate"

	// waitingRetry is how soon to look again while an app's namespace or the
	// controller's rights in it (both from the app-umbrella chart) are missing.
	waitingRetry = 15 * time.Second
)

// SecretWriter reads and writes generated Secrets.
type SecretWriter interface {
	// GetSecret returns nil when the Secret doesn't exist.
	GetSecret(ctx context.Context, namespace, name string) (*models.Secret, error)
	CreateSecret(ctx context.Context, namespace, name string, s models.Secret) error
	// UpdateSecret sets the given annotations and data and leaves the rest. It
	// fails when the Secret is no longer at s.ResourceVersion.
	UpdateSecret(ctx context.Context, namespace, name string, s models.Secret) error
}

type secretSpec struct {
	name   string
	keys   []string
	rotate time.Duration
}

var (
	secretKey   = regexp.MustCompile(`^[-._a-zA-Z0-9]{1,253}$`)
	rotateEvery = regexp.MustCompile(`^([1-9][0-9]{0,2})d$`)
)

// parseSecrets reads `secrets` of an effective blueprint, sorted by name.
func parseSecrets(bp map[string]any) (specs []secretSpec, problems []string) {
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	raw, ok := bp["secrets"]
	if !ok || raw == nil {
		return nil, nil
	}
	all, ok := raw.(map[string]any)
	if !ok {
		return nil, []string{"secrets must be a map"}
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if !dnsLabel.MatchString(name) {
			add("secret name %q is not a valid DNS label", name)
			continue
		}
		fields, ok := all[name].(map[string]any)
		if !ok {
			add("secrets.%s must be a map", name)
			continue
		}
		spec := secretSpec{name: name + SecretSuffix, keys: []string{"password"}}
		for f := range fields {
			if f != "keys" && f != "rotateEvery" {
				add("secrets.%s.%s is not a known field (keys, rotateEvery)", name, f)
			}
		}
		if v, ok := fields["keys"]; ok {
			list, _ := v.([]any)
			spec.keys = nil
			for _, k := range list {
				s, _ := k.(string)
				if !secretKey.MatchString(s) {
					add("secrets.%s.keys: %v is not a valid key", name, k)
					continue
				}
				spec.keys = append(spec.keys, s)
			}
			if len(list) == 0 {
				add("secrets.%s.keys must be a list with at least one key", name)
			}
		}
		every, _ := fields["rotateEvery"].(string)
		if m := rotateEvery.FindStringSubmatch(every); m != nil {
			days, _ := strconv.Atoi(m[1])
			spec.rotate = time.Duration(days) * 24 * time.Hour
		} else {
			add("secrets.%s.rotateEvery must be a number of days, such as 30d (a value that can't be replaced doesn't belong here)", name)
		}
		specs = append(specs, spec)
	}
	return specs, problems
}

// checkSecretRefs finds references to generated Secrets that nothing declares:
// the pod would never start.
func checkSecretRefs(where string, component map[string]any, specs []secretSpec) (problems []string) {
	envs, _ := component["env"].([]any)
	for _, e := range envs {
		env, _ := e.(map[string]any)
		from, _ := env["valueFrom"].(map[string]any)
		ref, _ := from["secretKeyRef"].(map[string]any)
		name, _ := ref["name"].(string)
		key, _ := ref["key"].(string)
		if !strings.HasSuffix(name, SecretSuffix) {
			continue
		}
		if !slices.ContainsFunc(specs, func(s secretSpec) bool { return s.name == name && slices.Contains(s.keys, key) }) {
			problems = append(problems, fmt.Sprintf("%s.env %v uses key %q of %s, which secrets does not declare", where, env["name"], key, name))
		}
	}
	return problems
}

// RunSecrets keeps the declared Secrets in place until ctx ends: every
// interval, after each write, and sooner while an app's namespace isn't ready.
func (s *Apps) RunSecrets(ctx context.Context, interval time.Duration) {
	if s.secrets == nil {
		return
	}
	for {
		next := interval
		if s.ReconcileSecrets(ctx) {
			next = min(waitingRetry, interval)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.secretsKick:
		case <-time.After(next):
		}
	}
}

// ReconcileSecrets creates missing Secrets and replaces the values of those
// that are due. It never deletes one.
// It reports whether some are still waiting for their namespace or rights.
func (s *Apps) ReconcileSecrets(ctx context.Context) (waiting bool) {
	ctx, span := s.tracer.Start(ctx, "apps.ReconcileSecrets")
	defer span.End()

	apps, err := s.store.List(ctx)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		s.log.ErrorContext(ctx, "secrets: list apps", "err", err)
		return false
	}
	for _, a := range apps {
		bp := EffectiveBlueprint(a.Name, a.Blueprint, s.cfg.Environment)
		if enabled, _ := bp["enabled"].(bool); !enabled {
			continue
		}
		specs, problems := parseSecrets(bp)
		if len(problems) > 0 { // stored before the controller knew the field
			s.log.ErrorContext(ctx, "secrets: invalid declaration", "app", a.Name, "problems", problems)
			continue
		}
		for _, spec := range specs {
			result, err := s.reconcileSecret(ctx, a, spec)
			attrs := []any{"app", a.Name, "secret", spec.name}
			switch {
			case errors.Is(err, models.ErrSecretAccess):
				waiting, result = true, "waiting"
				s.log.WarnContext(ctx, "secret waits for its namespace and rights", append(attrs, "err", err)...)
			case err != nil:
				result = "error"
				span.SetStatus(codes.Error, err.Error())
				s.log.ErrorContext(ctx, "secret failed", append(attrs, "err", err)...)
			case result != "":
				s.log.InfoContext(ctx, "secret "+result, attrs...)
			}
			if result != "" {
				span.AddEvent("secret", trace.WithAttributes(attribute.String("app", a.Name),
					attribute.String("secret", spec.name), attribute.String("result", result)))
				s.metrics.Secret(ctx, a.Name, spec.name, result)
			}
		}
	}
	return waiting
}

// reconcileSecret returns what it did, or "" when nothing was needed.
func (s *Apps) reconcileSecret(ctx context.Context, a *models.App, spec secretSpec) (string, error) {
	now := s.now().UTC()
	stamp := now.Format(time.RFC3339)
	cur, err := s.secrets.GetSecret(ctx, a.Name, spec.name)
	if err != nil {
		return "", err
	}
	if cur == nil {
		return "created", s.secrets.CreateSecret(ctx, a.Name, spec.name, models.Secret{
			Labels:      map[string]string{labelManagedBy: managerName, "app.kubernetes.io/name": a.Name},
			Annotations: map[string]string{annotationRotatedAt: stamp},
			Data:        newValues(spec.keys),
		})
	}
	if cur.Labels[labelManagedBy] != managerName {
		return "", fmt.Errorf("%s/%s exists and was not created by this controller", a.Name, spec.name)
	}

	upd := models.Secret{ResourceVersion: cur.ResourceVersion}
	last, err := time.Parse(time.RFC3339, cur.Annotations[annotationRotatedAt])
	switch {
	case cur.Annotations[annotationRotate] == "true",
		// A locked app keeps its values: replacing them restarts it.
		err == nil && !a.Locked && now.Sub(last) >= spec.rotate:
		upd.Annotations = map[string]string{annotationRotatedAt: stamp, annotationRotate: ""}
		upd.Data = newValues(spec.keys)
		return "rotated", s.secrets.UpdateSecret(ctx, a.Name, spec.name, upd)
	case err != nil: // annotation lost: count from now rather than surprise the app
		upd.Annotations = map[string]string{annotationRotatedAt: stamp}
	}
	missing := slices.DeleteFunc(slices.Clone(spec.keys), func(k string) bool { return len(cur.Data[k]) > 0 })
	if len(missing) > 0 {
		upd.Data = newValues(missing)
	}
	if upd.Annotations == nil && upd.Data == nil {
		return "", nil
	}
	return "completed", s.secrets.UpdateSecret(ctx, a.Name, spec.name, upd)
}

func newValues(keys []string) map[string][]byte {
	out := make(map[string][]byte, len(keys))
	for _, k := range keys {
		out[k] = newValue()
	}
	return out
}

// newValue returns 40 random letters and digits (238 bits): safe in URLs,
// shells and YAML, and with every class most password rules ask for.
func newValue() []byte {
	const lower, upper, digits = "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "0123456789"
	const alphabet = lower + upper + digits
	for {
		out := make([]byte, 0, 40)
		buf := make([]byte, 64)
		for len(out) < cap(out) {
			_, _ = rand.Read(buf) // never fails
			for _, b := range buf {
				// Six bits, dropping the two values past the alphabet, so every character is as likely.
				if i := int(b & 63); i < len(alphabet) && len(out) < cap(out) {
					out = append(out, alphabet[i])
				}
			}
		}
		if bytes.ContainsAny(out, lower) && bytes.ContainsAny(out, upper) && bytes.ContainsAny(out, digits) {
			return out
		}
	}
}
