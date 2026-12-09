package services

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nifty-bytes/app-versions-controller/internal/config"
)

var (
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// OCI distribution spec tag grammar.
	tagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	// OCI repository path grammar (lower-case components separated by /).
	imagePattern = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
)

// ValidationError is returned for requests that break a rule; it maps to HTTP 422.
type ValidationError struct{ Problems []string }

func (e *ValidationError) Error() string { return strings.Join(e.Problems, "; ") }

// EffectiveBlueprint returns the blueprint with the environment overlay merged
// in, the namespace forced to the app name, and any tags removed (tags only come
// from the version fields). It returns nil when bp is nil.
func EffectiveBlueprint(app string, bp map[string]any, environment string) map[string]any {
	if bp == nil {
		return nil
	}
	out := deepCopy(bp).(map[string]any)
	envs, _ := out["environments"].(map[string]any)
	delete(out, "environments")
	if overlay, ok := envs[environment].(map[string]any); ok {
		out = deepMerge(out, deepCopy(overlay).(map[string]any))
	}
	out["namespace"] = app
	delete(out, "imageRegistry")
	if _, ok := out["enabled"]; !ok {
		out["enabled"] = true
	}
	if comps, ok := out["components"].(map[string]any); ok {
		for _, c := range comps {
			if cm, ok := c.(map[string]any); ok {
				delete(cm, "tag")
				delete(cm, "imageRegistry")
			}
		}
	}
	return out
}

// CheckGuardrails validates an effective blueprint against the cluster limits.
func CheckGuardrails(app string, bp map[string]any, domain string, limits config.Limits) error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	maxCPU, errCPU := parseQuantity(limits.MaxCPU)
	maxMem, errMem := parseQuantity(limits.MaxMemory)
	if errCPU != nil || errMem != nil {
		add("controller limits are misconfigured")
	}

	compsRaw, hasComps := bp["components"]
	comps, ok := compsRaw.(map[string]any)
	if hasComps && !ok {
		add("components must be a map")
	}
	for _, name := range slices.Sorted(maps.Keys(comps)) {
		c, ok := comps[name].(map[string]any)
		if !ok {
			add("components.%s must be a map", name)
			continue
		}
		if !dnsLabel.MatchString(name) {
			add("component name %q is not a valid DNS label", name)
		}
		if r, ok := c["replicas"]; ok {
			n, err := parseQuantity(r)
			if err != nil || n != float64(int(n)) {
				add("components.%s.replicas must be a whole number", name)
			} else if limits.MaxReplicas > 0 && int(n) > limits.MaxReplicas {
				add("components.%s.replicas %d is above the limit of %d", name, int(n), limits.MaxReplicas)
			}
		}
		if res, ok := c["resources"].(map[string]any); ok {
			for _, kind := range []string{"requests", "limits"} {
				vals, _ := res[kind].(map[string]any)
				if v, ok := vals["cpu"]; ok && errCPU == nil {
					if q, err := parseQuantity(v); err != nil {
						add("components.%s.resources.%s.cpu: %v", name, kind, err)
					} else if q > maxCPU {
						add("components.%s.resources.%s.cpu %v is above the limit of %s", name, kind, v, limits.MaxCPU)
					}
				}
				if v, ok := vals["memory"]; ok && errMem == nil {
					if q, err := parseQuantity(v); err != nil {
						add("components.%s.resources.%s.memory: %v", name, kind, err)
					} else if q > maxMem {
						add("components.%s.resources.%s.memory %v is above the limit of %s", name, kind, v, limits.MaxMemory)
					}
				}
			}
		}
		if ing, ok := c["ingress"].(map[string]any); ok {
			if host, ok := ing["host"].(string); ok && host != "" {
				if !hostAllowed(app, strings.ToLower(host), domain) {
					add("components.%s.ingress.host %q must be %s.%s or end with .%s.%s", name, host, app, domain, app, domain)
				}
			}
		}
		if img, ok := c["imageName"].(string); ok && !imagePattern.MatchString(img) {
			add("components.%s.imageName %q is not a valid image repository", name, img)
		}
		// env[].valueFrom.secretKeyRef has no namespace field, so with the
		// namespace forced to the app name it can only reach the app's own secrets.
	}
	if len(problems) > 0 {
		return &ValidationError{Problems: problems}
	}
	return nil
}

func hostAllowed(app, host, domain string) bool {
	if domain == "" {
		return false
	}
	base := app + "." + domain
	return host == base || strings.HasSuffix(host, "."+base)
}

func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, val := range t {
			m[k] = deepCopy(val)
		}
		return m
	case []any:
		s := make([]any, len(t))
		for i, val := range t {
			s[i] = deepCopy(val)
		}
		return s
	default:
		return v
	}
}

// deepMerge merges src into dst; maps merge recursively, everything else is replaced.
func deepMerge(dst, src map[string]any) map[string]any {
	for k, sv := range src {
		if sm, ok := sv.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				dst[k] = deepMerge(dm, sm)
				continue
			}
		}
		dst[k] = sv
	}
	return dst
}
