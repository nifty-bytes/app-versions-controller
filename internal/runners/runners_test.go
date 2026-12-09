package runners

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type fakeLister struct {
	repos []Repo
	err   error
}

func (f fakeLister) ListRepos(context.Context, string) ([]Repo, error) { return f.repos, f.err }

type fakeKube struct {
	objects map[string]map[string]any // path -> object
	deleted []string
}

func (k *fakeKube) Apply(_ context.Context, path string, obj map[string]any) error {
	k.objects[path] = obj
	return nil
}

func (k *fakeKube) ListNames(_ context.Context, collection, selector string) ([]string, error) {
	var out []string
	for p, o := range k.objects {
		labels, _ := o["metadata"].(map[string]any)["labels"].(map[string]string)
		if strings.HasPrefix(p, collection+"/") && labels[managedByLabel] == managedBy && labels[componentLabel] == component {
			out = append(out, strings.TrimPrefix(p, collection+"/"))
		}
	}
	return out, nil
}

func (k *fakeKube) Delete(_ context.Context, path string) error {
	delete(k.objects, path)
	k.deleted = append(k.deleted, path)
	return nil
}

func repo(name string, topics ...string) Repo {
	r := Repo{Name: name, FullName: "nifty-bytes/" + name, Topics: topics}
	r.Owner.Login = "nifty-bytes"
	return r
}

const col = "/apis/actions.summerwind.dev/v1alpha1/namespaces/actions-runner/runnerdeployments"

func newReconciler(l Lister, k Kube) *Reconciler {
	return &Reconciler{
		GitHub: l, Kube: k, Owner: "nifty-bytes", Topic: "deploy-to-cluster", Namespace: "actions-runner",
		Template: map[string]any{"labels": []any{"github-runner"}, "dockerEnabled": false, "repository": "ignored"},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestReconcileCreatesAndDeletes(t *testing.T) {
	archived := repo("old", "deploy-to-cluster")
	archived.Archived = true
	k := &fakeKube{objects: map[string]map[string]any{
		// Created earlier for a repository that dropped the topic.
		col + "/gone-runner": {"metadata": map[string]any{"labels": map[string]string{managedByLabel: managedBy, componentLabel: component}}},
		// Not ours: must survive.
		col + "/manual-runner": {"metadata": map[string]any{"labels": map[string]string{}}},
	}}
	r := newReconciler(fakeLister{repos: []Repo{
		repo("authy", "go", "deploy-to-cluster"),
		repo("Demo.Go_WebApp", "deploy-to-cluster"),
		repo("notes"),
		archived,
	}}, k)

	res, err := r.Reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"nifty-bytes/authy", "nifty-bytes/Demo.Go_WebApp"}; !slices.Equal(res.Repositories, want) {
		t.Fatalf("repositories = %v, want %v", res.Repositories, want)
	}
	if !slices.Equal(k.deleted, []string{col + "/gone-runner"}) {
		t.Fatalf("deleted = %v", k.deleted)
	}
	if _, ok := k.objects[col+"/manual-runner"]; !ok {
		t.Fatal("unmanaged RunnerDeployment was deleted")
	}
	obj, ok := k.objects[col+"/authy-runner"]
	if !ok {
		t.Fatalf("authy-runner not applied: %v", k.objects)
	}
	b, _ := json.Marshal(obj)
	for _, s := range []string{`"repository":"nifty-bytes/authy"`, `"kind":"RunnerDeployment"`, `"replicas":1`, `"labels":["github-runner"]`} {
		if !strings.Contains(string(b), s) {
			t.Errorf("object misses %s: %s", s, b)
		}
	}
	if _, ok := k.objects[col+"/demo-go-webapp-runner"]; !ok {
		t.Errorf("demo-go-webapp-runner not applied")
	}
	if r.Template["repository"] != "ignored" {
		t.Error("template was mutated")
	}
}

func TestReconcileListFailureChangesNothing(t *testing.T) {
	k := &fakeKube{objects: map[string]map[string]any{
		col + "/authy-runner": {"metadata": map[string]any{"labels": map[string]string{managedByLabel: managedBy, componentLabel: component}}},
	}}
	_, err := newReconciler(fakeLister{err: errors.New("boom")}, k).Reconcile(context.Background())
	if err == nil || len(k.deleted) != 0 {
		t.Fatalf("err = %v, deleted = %v", err, k.deleted)
	}
}

func TestName(t *testing.T) {
	for in, want := range map[string]string{
		"authy":          "authy-runner",
		"Demo.Go_WebApp": "demo-go-webapp-runner",
		"--x--":          "x-runner",
	} {
		if got := Name(in); got != want {
			t.Errorf("Name(%q) = %q, want %q", in, got, want)
		}
	}
	long := Name(strings.Repeat("a", 80))
	if len(long) > 40 || !strings.HasSuffix(long, "-runner") || long == Name(strings.Repeat("a", 81)) {
		t.Errorf("long name %q", long)
	}
}

func TestGitHubListRepos(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.String())
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no auth", http.StatusUnauthorized)
			return
		}
		page := r.URL.Query().Get("page")
		var out []Repo
		if page == "1" {
			for range 100 {
				out = append(out, repo("a"))
			}
			other := repo("b")
			other.Owner.Login = "someone-else"
			out[0] = other
		} else {
			out = []Repo{repo("c", "deploy-to-cluster")}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()

	g := &GitHub{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	repos, err := g.ListRepos(context.Background(), "nifty-bytes")
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 100 || repos[99].Name != "c" || len(paths) != 2 || !strings.HasPrefix(paths[0], "/user/repos?affiliation=owner") {
		t.Fatalf("got %d repos, paths %v", len(repos), paths)
	}

	g.Token = ""
	paths = nil
	if _, err := g.ListRepos(context.Background(), "nifty-bytes"); err == nil || !strings.HasPrefix(paths[0], "/users/nifty-bytes/repos?type=owner") {
		t.Fatalf("err = %v, paths %v", err, paths)
	}
}
