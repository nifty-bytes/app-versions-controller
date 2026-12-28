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

### Database schema

When `blueprint.yaml` has a top-level `database:` section, `deploy.yaml` first sends
the repository's `db/` folder and the blueprint to
[schema-controller](https://github.com/nifty-bytes/schema-controller)
(`PUT /api/v1/schemas/{app}`, OIDC audience `schema-controller`). That controller plans
the schema against the live database and applies it as the database owner. If it
refuses the plan (a DROP or REVOKE without `allowDestructive`) or the apply fails, the
job fails before the `PUT` here, so the new version is not deployed. The plan and
result go to the job log and summary. Turn it off with `schema: false`. Point it
elsewhere with `schema-url`, `schema-audience` and `schema-dir`. This controller itself
passes `database:` through untouched.

### Deploy notes

After a successful `PUT`, `deploy.yaml` posts a one-line changelog to Discord. It reads
the commits between the previously deployed revision (`revision` from
`GET /api/v1/apps/{app}`) and the new commit with the job's `GITHUB_TOKEN`, and sends
them with an OIDC token (audience `go-agent`) to go-agent's `POST /deploy-notes`, which
asks the in-cluster LLM for the line and posts it. If the LLM is down or slow (15 s),
go-agent posts the newest commit subjects instead; if go-agent is unreachable, the note
goes to the job summary with a warning. The step never fails a deploy. Turn it off with
`notes: false`; point it elsewhere with `notes-url` / `notes-audience`. The controller
itself knows nothing about notes.

### Pushing images to Zot

Zot is also ClusterIP-only. Build on any runner with Docker, `docker save` the image to
`image.tar`, upload it as the `image` artifact, then call
[`.github/workflows/push-image.yaml`](.github/workflows/push-image.yaml), which pushes
it from the in-cluster runner with `crane`. No secrets needed: it logs in to Zot with
the job's GitHub OIDC token (audience `zot`), so give the calling job
`permissions: {contents: read, id-token: write}`. Zot only accepts pushes from the
default branch (`main` or `master`) of a `nifty-bytes` repository, to
`main-container-registry/<repository name>` or paths below it. Run `deploy.yaml` after it.
Set `registry.url` and `registry.imageRegistry` in the chart so the controller checks
tags in Zot and the cluster pulls from it.

## Generated secrets

A blueprint can declare Secrets for the controller to generate and rotate:

```yaml
secrets:
  admin:                  # Secret admin-generated, in the app's namespace
    keys: [password]      # default
    rotateEvery: 30d      # required
```

- Each key gets 40 random letters and digits. Values exist only in the cluster: they are
  never in the bucket, the API or the logs.
- On rotation every key of the Secret is replaced. Restarting the app is left to
  something like [Reloader](https://github.com/stakater/Reloader). A locked app is not
  rotated on schedule.
- There is no `never`: a lost Secret gets new values, for example when the cluster is
  rebuilt, so only declare what can be replaced. Keep an encryption key where it is backed up.
- `kubectl annotate secret admin-generated app-versions-controller/rotate=true` rotates
  at the next sync.
- A Secret with that name that the controller did not create is left alone, and nothing
  is ever deleted.
- The controller has no rights to Secrets of its own. The chart that renders the apps must
  give its service account `create` on Secrets, and `get` and `patch` on the declared ones,
  in the app's namespace. Until then it retries every 15 seconds.

## Guardrails

Applied to the blueprint after the environment overlay is merged in:

- `namespace` is forced to the app name; `tag` and `imageRegistry` fields in the blueprint are ignored.
- Ingress hosts must be `<app>.<domain>`, `<app>-internal.<domain>` or `*.<app>.<domain>`,
  or lie under one of the app's extra domains (`limits.apps.<app>.domains`, e.g. a vanity
  domain such as `nemplan.com`, which allows `nemplan.com` and any host under it).
  The name sets who can reach it: a first label ending in `-internal` is protected (behind
  Cloudflare Access), anything else is public. Only the first two work without extra
  Cloudflare setup (the wildcard tunnel route and free certificate cover one level);
  an extra domain needs the same three things once: a wildcard tunnel route, its DNS
  record and an Access app for `*-internal.<extra domain>`.
- `ingress.access` is `public` or `protected` and must match the host's name. Without a
  host the chart builds `<app>.<domain>` (public) or `<app>-internal.<domain>` (protected,
  the default). Only one component per app may leave the host out.
- Replicas, CPU and memory are capped (`MAX_REPLICAS`, `MAX_CPU`, `MAX_MEMORY`), raisable per app with `APP_LIMITS`.
- Env `secretKeyRef` can only reach secrets in the app's own namespace, because the namespace is forced. One to a `*-generated` Secret must match a declared secret and key.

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
| `SYNC_INTERVAL` | `5m` | Periodic re-render (picks up restored bucket versions) and check of the generated secrets |
| `OTEL_ENABLED`, `OTEL_EXPORTER_OTLP_ENDPOINT` | `false`, – | Telemetry |
| `KUBE_DISABLED` | `false` | Log the ConfigMap instead of applying it, and create no secrets (local runs) |

## Telemetry

With `OTEL_ENABLED=true`, traces and metrics go over OTLP/HTTP to
`OTEL_EXPORTER_OTLP_ENDPOINT` (for SigNoz: the collector on port 4318). Counters and
histograms are sent as deltas (SigNoz otherwise drops the first increment of
each new series); set `OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE` to
change that. Logs are
JSON on stdout with `trace_id` and `span_id` for correlation.

Traces: a server span per request named after the route, child spans for
`apps.Put`/`Render`/lock/delete, and client spans for S3, Kubernetes, the
registry and GitHub JWKS fetches. W3C trace context is propagated both ways.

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
| `avc.secrets` | counter | app, secret, result (created, completed, rotated, waiting, error) |
| `avc.app.version` | gauge (1 per component) | app, component, tag, locked |
| `avc.app.update.age` | gauge (s) | app |

The SigNoz dashboard "Platform controllers" in main-cluster
(`infrastructure/observability/signoz/dashboards`) charts these.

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
