# app-versions-controller

An in-cluster API that stores application image tags (and optional per-app
`blueprint.yaml`) in an S3 bucket and renders them into the ConfigMap that the
`app-umbrella` HelmRelease reads. It replaces a Git "overrides" repository and the
write token CI needs for it.

## How it fits

```
app repo CI ──(GitHub OIDC token, tags, blueprint)──▶ app-versions-controller
                                                        │ validates: token, repo owns app, tag exists, guardrails
                                                        ▼
                                                S3 bucket  apps/{app}.yaml (versioned)
                                                        │ renders
                                                        ▼
                                    ConfigMap app-versions-<env> (values.yaml) ──▶ Flux HelmRelease
```

- CI authenticates with its GitHub Actions OIDC token. No repository secrets.
- The first write registers the app to the calling repository; writes from any other repository are rejected.
- CI decides the tag. Tags are per component with an app-level default.
- The controller never reads Git repositories.

## API

| Method | Path | Auth | Purpose |
| --- | --- | --- | --- |
| `GET` | `/api/v1/apps` | none | List apps |
| `GET` | `/api/v1/apps/{app}` | none | Get one app (tags, blueprint, lock, source repo) |
| `PUT` | `/api/v1/apps/{app}` | CI | Upsert tags and/or blueprint |
| `POST` | `/api/v1/apps/{app}/lock` | admin | Freeze an app (optional body `{"reason": "..."}`) |
| `POST` | `/api/v1/apps/{app}/unlock` | admin | Unfreeze an app |
| `DELETE` | `/api/v1/apps/{app}` | admin | Remove an app |
| `POST` | `/api/v1/sync` | admin | Re-render the ConfigMap from the bucket |
| `GET` | `/healthz`, `/readyz`, `/version` | none | Probes |

`PUT` takes JSON or YAML:

```yaml
tag: main-abc123            # default for every component
components:
  web: {}                   # uses the default tag
  manager:
    tag: main-def456        # override
    image: authy-manager    # optional: registry path for the tag check
blueprint:                  # optional: replaces the stored blueprint
  components:
    web:
      port: 8080
      replicas: 2
      ingress: {enabled: true, host: authy.example.com}
  environments:
    development:
      components:
        web: {replicas: 1}
```

Tags and components are merged into what is stored; a blueprint replaces the stored one.
Status codes: `401` bad token, `403` wrong owner/repository or not admin, `422`
validation or guardrail failure (with a `problems` list), `423` app locked.

Admins are GitHub repositories listed in `ADMIN_REPOSITORIES`, or Kubernetes
service accounts listed in `ADMIN_SERVICE_ACCOUNTS` (verified with TokenReview).

### Calling it from CI

Use the reusable workflow [`.github/workflows/deploy.yaml`](.github/workflows/deploy.yaml)
after the image is pushed. It needs no repository secrets: it sends the caller's OIDC
token, the tag (default: the commit SHA) and `blueprint.yaml` when the repository has one.

```yaml
jobs:
  build: ...
  deploy:
    needs: build
    if: github.ref == 'refs/heads/main'
    permissions:
      contents: read
      id-token: write
    uses: nifty-bytes/app-versions-controller/.github/workflows/deploy.yaml@main
    with:
      app: my-app            # default: repository name
      # tag: ${{ github.sha }}
      # components: "{manager: {tag: other}}"
```

The job runs on `[self-hosted, github-runner]` by default (`runs-on` input), because
the controller is a ClusterIP service that only in-cluster runners can reach.

### Pushing images to Zot

Zot is also ClusterIP-only. Build on a GitHub-hosted runner, `docker save` the image to
`image.tar`, upload it as the `image` artifact, then call
[`.github/workflows/push-image.yaml`](.github/workflows/push-image.yaml), which pushes
it from the in-cluster runner with `crane`. No secrets needed. Run `deploy.yaml` after it.
Set `registry.url` and `registry.imageRegistry` in the chart so the controller checks
tags in Zot and the cluster pulls from it.

### Self-hosted runners per repository

The deploy job runs on an in-cluster runner, and on a personal GitHub account
runners can only be registered per repository. With `runners.enabled`, the
controller gives every repository of the owner that has a `blueprint.yaml` at its
root (default branch) its own actions-runner-controller `RunnerDeployment`
(`<repo>-runner` in `actions-runner`, labels `self-hosted, github-runner`), and
deletes it when the file is removed or the repository is archived. Forks are
skipped. So an app repository that deploys through the controller needs a
`blueprint.yaml`, even a minimal one.

Each pass lists the repositories once and checks for the file only in those
pushed since their last check. A pass where a check fails deletes nothing.

The controller never registers runners: ARC does. Without `runners.githubToken`
the controller sees public repositories only and shares GitHub's unauthenticated
limit of 60 requests an hour. For private repositories, give it a token: a
fine-grained one with "All repositories" and "Contents: read", or point
`runners.githubToken.fromSecret` at ARC's Secret to reuse its classic `repo`
token (one token to manage, but the controller can then use a write-capable
token; it only ever sends GET requests to GitHub). With `fromSecret` the chart
grants `get` on that one Secret, and the token is re-read every minute. The
controller's Role in the runner namespace covers `runnerdeployments` only, and it
only deletes the ones carrying its `app.kubernetes.io/managed-by` label.

## Guardrails

Applied to the blueprint after the environment overlay is merged in:

- `namespace` is forced to the app name; `tag` and `imageRegistry` fields in the blueprint are ignored.
- Ingress hosts must be `<app>.<domain>` or `*.<app>.<domain>`.
- Replicas, CPU and memory are capped (`MAX_REPLICAS`, `MAX_CPU`, `MAX_MEMORY`), raisable per app with `APP_LIMITS`.
- Env `secretKeyRef` can only reach secrets in the app's own namespace, because the namespace is forced.

## Configuration

All settings are environment variables; the chart's `values.yaml` maps to them.

| Variable | Default | |
| --- | --- | --- |
| `S3_ENDPOINT`, `S3_BUCKET`, `S3_REGION`, `S3_PREFIX` | –, `app-versions`, `us-east-1`, `apps/` | Bucket (path-style, e.g. RustFS) |
| `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY` | – | Bucket credentials |
| `CONFIGMAP_NAMESPACE`, `CONFIGMAP_NAME` | `flux-system`, `app-versions-development` | Rendered ConfigMap |
| `ENVIRONMENT`, `DOMAIN` | `development`, – | Blueprint overlay and ingress domain |
| `ALLOWED_OWNERS`, `ALLOWED_REFS` | –, any | Token policy (comma-separated) |
| `ADMIN_REPOSITORIES`, `ADMIN_SERVICE_ACCOUNTS` | – | Admin identities |
| `OIDC_AUDIENCE` | `app-versions-controller` | Audience CI must request |
| `REGISTRY_URL`, `REGISTRY_USERNAME`, `REGISTRY_PASSWORD` | – | Tag existence check (off when unset) |
| `IMAGE_REGISTRY` | – | Registry host rendered as `imageRegistry` on every component (off when unset) |
| `MAX_REPLICAS`, `MAX_CPU`, `MAX_MEMORY`, `APP_LIMITS` | `3`, `2`, `4Gi`, – | Guardrails |
| `SYNC_INTERVAL` | `5m` | Periodic re-render (picks up restored bucket versions) |
| `RUNNERS_ENABLED`, `RUNNERS_OWNER`, `RUNNERS_FILE` | `false`, first allowed owner, `blueprint.yaml` | Per-repository runners |
| `RUNNERS_NAMESPACE`, `RUNNERS_INTERVAL`, `RUNNERS_REPLICAS`, `RUNNERS_TEMPLATE` | `actions-runner`, `5m`, `1`, – | Runner placement and `spec.template.spec` (JSON) |
| `GITHUB_TOKEN`, `GITHUB_TOKEN_SECRET`, `GITHUB_API_URL` | –, –, `https://api.github.com` | Repository listing and file checks (public only without a token); `GITHUB_TOKEN_SECRET` is `namespace/name/key` |
| `OTEL_ENABLED`, `OTEL_EXPORTER_OTLP_ENDPOINT` | `false`, – | Telemetry |
| `KUBE_DISABLED` | `false` | Log the ConfigMap instead of applying it (local runs) |

## Telemetry

With `OTEL_ENABLED=true`, traces and metrics go over OTLP/HTTP to
`OTEL_EXPORTER_OTLP_ENDPOINT` (for SigNoz: the collector on port 4318). Logs are
JSON on stdout with `trace_id` and `span_id` for correlation.

Traces: a server span per request named after the route, child spans for
`apps.Put`/`Render`/lock/delete, and client spans for S3, Kubernetes, the
registry, GitHub JWKS fetches, repository listing and file checks, plus a `runners.reconcile`
span per runner pass. W3C trace context is propagated both ways.

| Metric | Type | Attributes |
| --- | --- | --- |
| `http.server.request.duration` | histogram (s) | method, route, status |
| `http.server.active_requests` | up-down counter | method |
| `http.client.request.duration` | histogram (s) | peer.service, method, status |
| `avc.app.writes` | counter | operation, app, result |
| `avc.auth.failures` | counter | reason |
| `avc.registry.checks` | counter | result |
| `avc.render.total`, `avc.render.duration` | counter, histogram (s) | trigger, result |
| `avc.render.last_success` | gauge | |
| `avc.apps` | gauge | locked |
| `avc.runners.reconciles`, `avc.runners.reconcile.duration` | counter, histogram (s) | result |
| `avc.runners` | gauge | |

## Operations

- Runs as one replica: writes are serialised in memory.
- Rollback: write an older tag, or restore an older object version in the bucket
  (the next sync renders it). Lock the app first so CI does not overwrite it.
- Dry run: set `configMap.name` to another name and compare it with the live one.

## Install

```sh
helm install app-versions-controller \
  oci://ghcr.io/nifty-bytes/charts/app-versions-controller --version <version>
```

## Develop

Go 1.27. The only direct dependencies are OpenTelemetry and a YAML parser; HTTP,
S3 (SigV4), JWT verification and the Kubernetes calls use the standard library.

```sh
make test   # go test -race ./...
make lint   # gofmt, go vet, helm lint
make run    # local run; ConfigMap is logged, not applied
```

Layout: `cmd/service` (main), `internal/http` (routes, controllers, middleware),
`internal/services` (business logic, guardrails, rendering), `internal/repositories`
(bucket storage), and small clients in `internal/s3`, `internal/oidc`,
`internal/kube` and `internal/registry`.

## Release

Releases are automated with [release-please](https://github.com/googleapis/release-please).
Merge pull requests with **squash merge**: the PR title becomes the commit on `main`,
so it must be a conventional commit (`feat:`, `fix(s3):`, `feat!:`); CI checks it.
The release job only runs after the `ci` checks pass on `main`. Each merge to `main`
updates a release PR with the next version and the changelog; merging that PR tags
`vX.Y.Z` and publishes, with only the built-in `GITHUB_TOKEN`:

- image `ghcr.io/nifty-bytes/app-versions-controller:X.Y.Z`
- chart `oci://ghcr.io/nifty-bytes/charts/app-versions-controller` version `X.Y.Z`

Pushing a `vX.Y.Z` tag by hand publishes too. While the version is below 1.0,
`feat` bumps the minor version and breaking changes do too.

Repository setting needed once: Settings → Actions → General → "Allow GitHub Actions
to create and approve pull requests". After the first release, set both ghcr
packages to **public** so clusters can pull them without credentials.

## Security

This repository is public. Never commit credentials, kubeconfigs or decrypted
SOPS files. Cluster-specific values and secrets belong in the cluster repo.

## License

Proprietary, all rights reserved. See [LICENSE](LICENSE).
