// Package runners keeps one self-hosted GitHub Actions runner per opted-in
// repository. nifty-bytes is a personal account, where runners can only be
// registered per repository, so every app repository needs its own
// RunnerDeployment (actions-runner-controller, summerwind API).
//
// A repository opts in with a GitHub topic (default deploy-to-cluster). The
// reconciler lists the owner's repositories, applies a RunnerDeployment for each
// one with the topic, and deletes the RunnerDeployments it created for
// repositories that no longer have it. It only touches objects carrying its
// managed-by label.
package runners

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nifty-bytes/app-versions-controller/internal/metrics"
	"github.com/nifty-bytes/app-versions-controller/internal/tracer"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

const (
	apiVersion = "actions.summerwind.dev/v1alpha1"
	resource   = "runnerdeployments"

	managedByLabel = "app.kubernetes.io/managed-by"
	managedBy      = "app-versions-controller"
	componentLabel = "app.kubernetes.io/component"
	component      = "repo-runner"
	repoAnnotation = "app-versions-controller/repository"
)

// Lister lists an owner's repositories.
type Lister interface {
	ListRepos(ctx context.Context, owner string) ([]Repo, error)
}

// Kube is the part of the Kubernetes client the reconciler uses.
type Kube interface {
	Apply(ctx context.Context, path string, obj map[string]any) error
	ListNames(ctx context.Context, path, labelSelector string) ([]string, error)
	Delete(ctx context.Context, path string) error
}

// Reconciler creates and deletes per-repository RunnerDeployments.
type Reconciler struct {
	GitHub    Lister
	Kube      Kube
	Owner     string
	Topic     string
	Namespace string
	// Template is the RunnerDeployment's spec.template.spec; repository is set
	// per repository and overrides any value here.
	Template map[string]any
	// Replicas per repository; 0 means 1.
	Replicas int
	Log      *slog.Logger
}

// Result says what one reconcile did.
type Result struct {
	Repositories []string // repositories with a runner, owner/name
	Deleted      []string // RunnerDeployments removed
}

// Reconcile runs one pass. A failure to list repositories changes nothing.
func (r *Reconciler) Reconcile(ctx context.Context) (res Result, err error) {
	ctx, span := otel.Tracer(tracer.Name).Start(ctx, "runners.reconcile")
	start := time.Now()
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.SetAttributes(attribute.Int("runners.count", len(res.Repositories)),
			attribute.Int("runners.deleted", len(res.Deleted)))
		span.End()
		metrics.Get().RunnerReconcile(ctx, time.Since(start).Seconds(), len(res.Repositories), err)
	}()

	repos, err := r.GitHub.ListRepos(ctx, r.Owner)
	if err != nil {
		return res, err
	}
	want := map[string]Repo{} // RunnerDeployment name -> repo
	for _, repo := range repos {
		if repo.Archived || repo.Disabled || !slices.Contains(repo.Topics, r.Topic) {
			continue
		}
		want[Name(repo.Name)] = repo
	}

	collection := fmt.Sprintf("/apis/%s/namespaces/%s/%s", apiVersion, r.Namespace, resource)
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(want)) {
		repo := want[name]
		if err := r.Kube.Apply(ctx, collection+"/"+name, r.object(name, repo.FullName)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo.FullName, err))
			continue
		}
		res.Repositories = append(res.Repositories, repo.FullName)
	}

	have, err := r.Kube.ListNames(ctx, collection, managedByLabel+"="+managedBy+","+componentLabel+"="+component)
	if err != nil {
		return res, errors.Join(append(errs, err)...)
	}
	for _, name := range have {
		if _, ok := want[name]; ok {
			continue
		}
		if err := r.Kube.Delete(ctx, collection+"/"+name); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", name, err))
			continue
		}
		res.Deleted = append(res.Deleted, name)
		r.Log.InfoContext(ctx, "runner removed", "runnerdeployment", name)
	}
	return res, errors.Join(errs...)
}

func (r *Reconciler) object(name, fullName string) map[string]any {
	spec := maps.Clone(r.Template)
	if spec == nil {
		spec = map[string]any{}
	}
	spec["repository"] = fullName
	replicas := r.Replicas
	if replicas <= 0 {
		replicas = 1
	}
	return map[string]any{
		"apiVersion": apiVersion,
		"kind":       "RunnerDeployment",
		"metadata": map[string]any{
			"name":        name,
			"namespace":   r.Namespace,
			"labels":      map[string]string{managedByLabel: managedBy, componentLabel: component},
			"annotations": map[string]string{repoAnnotation: fullName},
		},
		"spec": map[string]any{
			"replicas": replicas,
			"template": map[string]any{"spec": spec},
		},
	}
}

var invalid = regexp.MustCompile(`[^a-z0-9-]+`)

// Name is the RunnerDeployment name for a repository: <repo>-runner, made a
// valid DNS label. Long names are shortened with a hash so runner pod names,
// which add suffixes, stay under 63 characters.
func Name(repo string) string {
	n := strings.Trim(invalid.ReplaceAllString(strings.ToLower(repo), "-"), "-")
	if n == "" {
		n = "repo"
	}
	const maxLen = 40 // leaves room for "-runner" and ARC's pod suffixes
	if len(n) > maxLen-len("-runner") {
		sum := sha256.Sum256([]byte(repo))
		n = strings.TrimRight(n[:maxLen-len("-runner")-9], "-") + "-" + hex.EncodeToString(sum[:])[:8]
	}
	return n + "-runner"
}

// Loop reconciles at startup and then every interval until ctx ends.
func (r *Reconciler) Loop(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	var last string
	for {
		res, err := r.Reconcile(ctx)
		if err != nil {
			r.Log.ErrorContext(ctx, "runner reconcile failed", "err", err)
		}
		if s := strings.Join(res.Repositories, ","); s != last && err == nil {
			r.Log.InfoContext(ctx, "runners reconciled", "repositories", res.Repositories, "topic", r.Topic)
			last = s
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
