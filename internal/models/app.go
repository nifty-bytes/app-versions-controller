// Package models holds the app record stored in the bucket and the API payloads.
package models

import (
	"errors"
	"time"
)

// App is stored as apps/<name>.yaml in the bucket.
type App struct {
	Name string `yaml:"name" json:"name"`
	// Repository is the GitHub repository (owner/name) registered by the first write.
	Repository string `yaml:"repository" json:"repository"`
	// Tag is the default tag for every component without its own tag.
	Tag        string                      `yaml:"tag,omitempty" json:"tag,omitempty"`
	Components map[string]ComponentVersion `yaml:"components,omitempty" json:"components,omitempty"`
	// Blueprint is the app's blueprint.yaml, as sent by CI.
	Blueprint map[string]any `yaml:"blueprint,omitempty" json:"blueprint,omitempty"`

	Locked     bool       `yaml:"locked,omitempty" json:"locked"`
	LockedBy   string     `yaml:"lockedBy,omitempty" json:"lockedBy,omitempty"`
	LockedAt   *time.Time `yaml:"lockedAt,omitempty" json:"lockedAt,omitempty"`
	LockReason string     `yaml:"lockReason,omitempty" json:"lockReason,omitempty"`

	UpdatedAt time.Time `yaml:"updatedAt" json:"updatedAt"`
	UpdatedBy string    `yaml:"updatedBy" json:"updatedBy"`
	// Revision is the commit that produced the current version, from the token's sha claim.
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
}

// ComponentVersion is the per-component override.
type ComponentVersion struct {
	Tag string `yaml:"tag,omitempty" json:"tag,omitempty"`
	// Image is the repository path in the registry, used only for the tag check.
	// Defaults to the blueprint's imageName, then <app>-<component>.
	Image string `yaml:"image,omitempty" json:"image,omitempty"`
}

// PutRequest is the body of PUT /api/v1/apps/{app}. It may be JSON or YAML.
// Tags and components are merged into the stored app; a blueprint replaces the stored one.
type PutRequest struct {
	Tag        string                      `yaml:"tag" json:"tag"`
	Components map[string]ComponentVersion `yaml:"components" json:"components"`
	Blueprint  map[string]any              `yaml:"blueprint" json:"blueprint"`
}

// LockRequest is the optional body of POST /api/v1/apps/{app}/lock.
type LockRequest struct {
	Reason string `yaml:"reason" json:"reason"`
}

// Identity is the authenticated caller.
type Identity struct {
	// Kind is github or kubernetes.
	Kind string
	// Subject is the repository (github) or the service account username (kubernetes).
	Subject    string
	Repository string
	Ref        string
	SHA        string
	Workflow   string
	Admin      bool
}

// String is used in UpdatedBy and LockedBy.
func (i Identity) String() string {
	if i.Kind == "github" {
		s := i.Repository
		if i.Ref != "" {
			s += "@" + i.Ref
		}
		return s
	}
	return i.Subject
}

// ErrSecretAccess means a Secret's namespace, or the rights in it, don't exist (yet).
var ErrSecretAccess = errors.New("no access to the secret")

// Secret is the part of a Kubernetes Secret the controller works with.
type Secret struct {
	ResourceVersion string
	Labels          map[string]string
	Annotations     map[string]string
	Data            map[string][]byte
}
