# app-versions-controller

An in-cluster API that stores application image tags (and optional per-app
`blueprint.yaml`) in an S3 bucket and renders them into the ConfigMap that the
`app-umbrella` HelmRelease reads. It replaces a Git "overrides" repository and the
write token CI needs for it.

> **Status:** scaffold. The binary only serves `/healthz`, `/readyz` and `/version`.

## How it fits

```
app repo CI ──(GitHub OIDC token, tags, blueprint.yaml)──▶ app-versions-controller
                                                             │ validates (tag exists, repo allowed, guardrails)
                                                             ▼
                                                     S3 bucket  apps/{app}.yaml (versioned)
                                                             │ renders
                                                             ▼
                                         ConfigMap app-versions-<env> (values.yaml) ──▶ Flux HelmRelease
```

- CI authenticates with its GitHub Actions OIDC token. No repository secrets.
- CI decides the tag. Tags are per component with an app-level default.
- The controller never reads Git repositories.

## Planned API

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/api/v1/apps` | List apps |
| `GET` | `/api/v1/apps/{app}` | Get one app |
| `PUT` | `/api/v1/apps/{app}` | Upsert tags and/or blueprint |
| `POST` | `/api/v1/apps/{app}/lock`, `/unlock` | Freeze / unfreeze an app |
| `DELETE` | `/api/v1/apps/{app}` | Remove an app |
| `POST` | `/api/v1/sync` | Re-render the ConfigMap from the bucket |

## Install

```sh
helm install app-versions-controller \
  oci://ghcr.io/nifty-bytes/charts/app-versions-controller --version <version>
```

## Develop

```sh
go run ./cmd/app-versions-controller --listen :8080
helm lint charts/app-versions-controller
```

## Release

Push a tag `vX.Y.Z`. The `release` workflow publishes, with only the built-in `GITHUB_TOKEN`:

- image `ghcr.io/nifty-bytes/app-versions-controller:X.Y.Z`
- chart `oci://ghcr.io/nifty-bytes/charts/app-versions-controller` version `X.Y.Z`

After the first release, set both packages to **public** in their GitHub package
settings so clusters can pull them without credentials.

## Security

This repository is public. Never commit credentials, kubeconfigs or decrypted
SOPS files. Cluster-specific values and secrets belong in the cluster repo.

## License

Proprietary, all rights reserved. See [LICENSE](LICENSE).
