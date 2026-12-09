// Package config loads the controller configuration from environment variables.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Limits are the guardrails applied to an app's blueprint.
type Limits struct {
	MaxReplicas int    `json:"maxReplicas,omitempty"`
	MaxCPU      string `json:"maxCpu,omitempty"`
	MaxMemory   string `json:"maxMemory,omitempty"`
}

// Config holds all runtime settings.
type Config struct {
	ListenAddr string
	LogLevel   string
	Version    string

	// Environment selects the blueprint `environments.<name>` overlay.
	Environment string
	// Domain is the base domain ingress hosts must live under.
	Domain string

	S3Endpoint  string
	S3Region    string
	S3Bucket    string
	S3Prefix    string
	S3AccessKey string
	S3SecretKey string

	ConfigMapNamespace string
	ConfigMapName      string
	// KubeDisabled renders to the log instead of the Kubernetes API (local development).
	KubeDisabled bool

	RegistryURL      string
	RegistryUsername string
	RegistryPassword string
	// ImageRegistry, when set, is the registry host every component is pulled
	// from (rendered as components.<c>.imageRegistry), e.g. zot.zot.svc.cluster.local:5000.
	ImageRegistry string

	OIDCIssuer           string
	OIDCAudience         string
	AllowedOwners        []string
	AllowedRefs          []string
	AdminRepositories    []string
	AdminServiceAccounts []string

	DefaultLimits Limits
	AppLimits     map[string]Limits

	SyncInterval time.Duration

	// Runners: one self-hosted runner per repository with RunnersFile at its root.
	RunnersEnabled   bool
	RunnersOwner     string
	RunnersFile      string
	RunnersNamespace string
	RunnersInterval  time.Duration
	RunnersReplicas  int
	// RunnersTemplate is the RunnerDeployment spec.template.spec (JSON).
	RunnersTemplate map[string]any
	GitHubAPIURL    string
	// GitHubToken is optional; without it only public repositories are seen.
	GitHubToken string
	// GitHubTokenSecret, "namespace/name/key", reads the token from a Secret
	// through the API instead (e.g. ARC's token), overriding GitHubToken.
	GitHubTokenSecret string

	OtelEnabled     bool
	OtelServiceName string
}

// Load reads the configuration from the environment.
func Load(version string) (*Config, error) {
	c := &Config{
		ListenAddr:  env("LISTEN_ADDR", ":8080"),
		LogLevel:    env("LOG_LEVEL", "info"),
		Version:     version,
		Environment: env("ENVIRONMENT", "development"),
		Domain:      strings.ToLower(env("DOMAIN", "")),

		S3Endpoint:  env("S3_ENDPOINT", ""),
		S3Region:    env("S3_REGION", "us-east-1"),
		S3Bucket:    env("S3_BUCKET", "app-versions"),
		S3Prefix:    env("S3_PREFIX", "apps/"),
		S3AccessKey: env("S3_ACCESS_KEY_ID", os.Getenv("AWS_ACCESS_KEY_ID")),
		S3SecretKey: env("S3_SECRET_ACCESS_KEY", os.Getenv("AWS_SECRET_ACCESS_KEY")),

		ConfigMapNamespace: env("CONFIGMAP_NAMESPACE", "flux-system"),
		ConfigMapName:      env("CONFIGMAP_NAME", "app-versions-development"),

		RegistryURL:      strings.TrimSuffix(env("REGISTRY_URL", ""), "/"),
		RegistryUsername: env("REGISTRY_USERNAME", ""),
		RegistryPassword: env("REGISTRY_PASSWORD", ""),
		ImageRegistry:    strings.TrimSuffix(env("IMAGE_REGISTRY", ""), "/"),

		OIDCIssuer:           env("OIDC_ISSUER", "https://token.actions.githubusercontent.com"),
		OIDCAudience:         env("OIDC_AUDIENCE", "app-versions-controller"),
		AllowedOwners:        list("ALLOWED_OWNERS"),
		AllowedRefs:          list("ALLOWED_REFS"),
		AdminRepositories:    list("ADMIN_REPOSITORIES"),
		AdminServiceAccounts: list("ADMIN_SERVICE_ACCOUNTS"),

		DefaultLimits: Limits{
			MaxCPU:    env("MAX_CPU", "2"),
			MaxMemory: env("MAX_MEMORY", "4Gi"),
		},

		OtelServiceName: env("OTEL_SERVICE_NAME", "app-versions-controller"),

		RunnersOwner:      env("RUNNERS_OWNER", ""),
		RunnersFile:       strings.Trim(env("RUNNERS_FILE", "blueprint.yaml"), "/"),
		RunnersNamespace:  env("RUNNERS_NAMESPACE", "actions-runner"),
		GitHubAPIURL:      env("GITHUB_API_URL", "https://api.github.com"),
		GitHubToken:       strings.TrimSpace(os.Getenv("GITHUB_TOKEN")),
		GitHubTokenSecret: env("GITHUB_TOKEN_SECRET", ""),
	}

	var err error
	if c.DefaultLimits.MaxReplicas, err = intEnv("MAX_REPLICAS", 3); err != nil {
		return nil, err
	}
	if c.KubeDisabled, err = boolEnv("KUBE_DISABLED", false); err != nil {
		return nil, err
	}
	if c.OtelEnabled, err = boolEnv("OTEL_ENABLED", false); err != nil {
		return nil, err
	}
	if c.SyncInterval, err = durationEnv("SYNC_INTERVAL", 5*time.Minute); err != nil {
		return nil, err
	}
	if c.RunnersEnabled, err = boolEnv("RUNNERS_ENABLED", false); err != nil {
		return nil, err
	}
	if c.RunnersInterval, err = durationEnv("RUNNERS_INTERVAL", 5*time.Minute); err != nil {
		return nil, err
	}
	if c.RunnersReplicas, err = intEnv("RUNNERS_REPLICAS", 1); err != nil {
		return nil, err
	}
	if raw := os.Getenv("RUNNERS_TEMPLATE"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.RunnersTemplate); err != nil {
			return nil, fmt.Errorf("RUNNERS_TEMPLATE: %w", err)
		}
	}
	if raw := os.Getenv("APP_LIMITS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.AppLimits); err != nil {
			return nil, fmt.Errorf("APP_LIMITS: %w", err)
		}
	}

	if c.S3Endpoint == "" {
		return nil, fmt.Errorf("S3_ENDPOINT is required")
	}
	if c.S3AccessKey == "" || c.S3SecretKey == "" {
		return nil, fmt.Errorf("S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY are required")
	}
	if len(c.AllowedOwners) == 0 {
		return nil, fmt.Errorf("ALLOWED_OWNERS is required")
	}
	if c.RunnersEnabled {
		if c.RunnersOwner == "" {
			c.RunnersOwner = c.AllowedOwners[0]
		}
		if c.GitHubTokenSecret != "" && len(strings.Split(c.GitHubTokenSecret, "/")) != 3 {
			return nil, fmt.Errorf("GITHUB_TOKEN_SECRET must be namespace/name/key")
		}
		if c.RunnersInterval < time.Minute {
			return nil, fmt.Errorf("RUNNERS_INTERVAL must be at least 1m")
		}
	}
	return c, nil
}

// LimitsFor returns the guardrails for an app: the defaults with any per-app override applied.
func (c *Config) LimitsFor(app string) Limits {
	l := c.DefaultLimits
	if o, ok := c.AppLimits[app]; ok {
		if o.MaxReplicas > 0 {
			l.MaxReplicas = o.MaxReplicas
		}
		if o.MaxCPU != "" {
			l.MaxCPU = o.MaxCPU
		}
		if o.MaxMemory != "" {
			l.MaxMemory = o.MaxMemory
		}
	}
	return l
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func list(key string) []string {
	var out []string
	for _, p := range strings.Split(os.Getenv(key), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func intEnv(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}

func boolEnv(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s: %w", key, err)
	}
	return b, nil
}

func durationEnv(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}
