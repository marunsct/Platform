# Releases

A release is made by pushing a tag. `.github/workflows/release.yml` then runs every check of the repository
(`ci.yml`) and, only if all pass, publishes to the repository owner's registry:

| Artefact | Reference |
|---|---|
| Control plane image, linux/amd64 and linux/arm64 | `ghcr.io/<owner>/maturad:X.Y.Z` |
| Keycloak with Matura's extension, linux/amd64 and linux/arm64 | `ghcr.io/<owner>/matura-keycloak:X.Y.Z` |
| Helm chart | `oci://ghcr.io/<owner>/charts/matura`, version `X.Y.Z` |
| Command-line tools (`matura`, `matura-conformance`) as an image, linux/amd64 and linux/arm64 | `ghcr.io/<owner>/matura-cli:X.Y.Z` |
| GitHub release | the changelog's notes, with the chart and the tools' binaries attached, and `checksums.txt` with its signature |

Images carry an SBOM and build provenance as attestations. Images and chart are signed with
[cosign](https://docs.sigstore.dev/), keyless: the signature names the release workflow and the tag. No signing key
or registry password is stored in the repository; the workflow uses its own short-lived token.

## Making a release

1. In one commit on `main`:
   - head the notes in `CHANGELOG.md` `## X.Y.Z - <date>` (leave an empty `## Unreleased` above them);
   - set `version` and `appVersion` in `deploy/helm/matura/Chart.yaml` to `X.Y.Z`.
2. Check it: `make release-check TAG=vX.Y.Z` (needs helm).
3. Tag that commit and push the tag:

   ```sh
   git tag -a vX.Y.Z -m "Matura X.Y.Z"
   git push origin vX.Y.Z
   ```

A tag such as `vX.Y.Z-rc.1` makes a pre-release. The chart's versions must say `X.Y.Z` (or the same with a suffix);
the published chart and images take the tag's full version. Without a changelog section of its own, a pre-release
takes that of `X.Y.Z`, or else the notes under `## Unreleased`. The release page shows the first 100,000 characters of
the notes and links to the rest: GitHub takes 125,000. No `latest` tag is pushed.

The images are published first, then the chart and the tools, then the release. If a job fails, fix the cause and re-run
**the failed jobs only**: running all of them again replaces images that are already public. Once anything has been published under a version, do not
move its tag: release the next version.

### First release of a repository

`ghcr.io` creates packages as private. After the first release, make `maturad`, `matura-keycloak`, `matura-cli` and
`charts/matura` public in each package's settings (or give clusters a pull secret). A fork releases to its own owner, and its chart
installs its own images.

## Go SDK tags

`sdk/go` is a Go module of its own, so its versions are tags named `sdk/go/vX.Y.Z`. They do not start the release
workflow, and the workflow does not create them. When the SDK of a release is to be published, run on the released
commit:

```sh
git tag sdk/go/vX.Y.Z <commit>
git push origin sdk/go/vX.Y.Z
```

Never move or reuse such a tag: the Go module proxy keeps the first content it saw. Version 2 or later would also
need the module path to end in `/v2`.

The TypeScript and Python packages are not published by this workflow.

## Checking what you deploy

```sh
identity=https://github.com/<owner>/Platform/.github/workflows/release.yml@refs/tags/vX.Y.Z
issuer=https://token.actions.githubusercontent.com
for artefact in maturad matura-keycloak matura-cli charts/matura; do
  cosign verify "ghcr.io/<owner>/$artefact:X.Y.Z" --certificate-identity "$identity" --certificate-oidc-issuer "$issuer"
done
docker buildx imagetools inspect ghcr.io/<owner>/maturad:X.Y.Z --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/<owner>/maturad:X.Y.Z --format '{{ json .Provenance }}'
docker run --rm ghcr.io/<owner>/maturad:X.Y.Z version
```

The binaries, from the folder you downloaded them to with `checksums.txt` and `checksums.txt.sigstore.json`:

```sh
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "$identity" --certificate-oidc-issuer "$issuer"
sha256sum --check --ignore-missing checksums.txt
```

## Checks and dependency updates

`ci.yml` runs on pull requests and on pushes to `main`. The same checks run locally:

| Job | Locally |
|---|---|
| `go` | `python3 scripts/spdx.py --check`, `go mod tidy -diff` (both modules), `make fmt-check vet`, `go test -race ./...`, with `MATURA_TEST_DATABASE_URL` and `MATURA_TEST_OPENFGA_URL` (`scripts/ci/service.sh`) |
| `sdk-go` | `go vet` and `go test -race ./...` in `sdk/go` on the oldest and the newest Go release the module supports (1.26, 1.27), with Postgres |
| `provisioner` | `go test -race` of `internal/placement`, `internal/api` and `internal/store` on password-auth Postgres 16 and 18 (the versions tested for registered database servers) |
| `valkey` | on Valkey 9, Valkey 8 and Redis 7: `scripts/test-valkey.sh`, then `go test -race -run Valkey ./internal/placement ./internal/api ./internal/conformance` |
| `portal` | `npm run typecheck && npm test` in `web/portal`, then `make portal-dist-check` |
| `sdk-react` | Types and tests of `sdk/react`, some against the TypeScript sign-in kit |
| `sdk-typescript`, `sdk-python` | `npm test` in `sdk/typescript`, then `require()` and `import` of the built package on Node.js 20; `uv run pytest` in `sdk/python` on 3.11 and 3.14 |
| `sdk-routing` | `scripts/e2e-routing.sh`: the SDKs' routing, cache helpers and (Python) Celery against a real `maturad`, Postgres and Valkey |
| `sdk-packages` | `make sdk-check` |
| `keycloak-extension` | `mvn verify` in `keycloak/extensions` |
| `deploy` | `deploy/helm/matura/ci/test-alerts.sh`, then `make deploy-check` |
| `vulnerabilities` | `make vulncheck audit` |
| `images` | `docker buildx build` of `Dockerfile` and `keycloak/Dockerfile` for amd64 and arm64; the maturad image must report its version |
| `e2e` | `make e2e` |
| `workflows` | `make actionlint`, `scripts/ci/check-action-pins.sh`, `scripts/release/test.sh` |

The portal's committed bundle (`internal/portal/dist`) must be the build of its source: after changing `web/portal`,
run `make portal` with the Node release in `.node-version` and commit the result.

Dependabot (`.github/dependabot.yml`) proposes updates of Go modules, npm and uv packages, Maven dependencies, base
and Compose images, the chart's image tags and the actions. It does not see the tool versions written in
`ci.yml` (also its Postgres 18, Valkey and Redis images), the `Makefile` (govulncheck, actionlint), `.node-version`,
the check images in `deploy/test.sh`, the Prometheus image of `ci/test-alerts.sh`, the Valkey image in
`scripts/e2e.sh` or the Dockerfiles in `e2e/`: review
those when you release.
