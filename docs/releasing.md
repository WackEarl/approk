# Releases and how to verify them

Every version tag (`v1.0.0`, `v1.0.0-rc8`) runs `.github/workflows/release.yml`. It first runs the full CI workflow and only continues when it is green. It then publishes:

| What | Where | Proof |
| --- | --- | --- |
| Binaries for `linux/amd64` and `linux/arm64` | release assets `approk-<tag>-linux-<arch>` | `SHA256SUMS`, signature, attestation |
| Checksums | release asset `SHA256SUMS` | keyless cosign signature `SHA256SUMS.sigstore.json` |
| SBOM per binary (SPDX) | release assets `approk-<tag>-linux-<arch>.spdx.json` | covered by `SHA256SUMS` |
| Build provenance (SLSA) | release asset `provenance.intoto.jsonl` (the signed attestation bundle) | Sigstore signature in the bundle |
| Container image | `ghcr.io/wackearl/approk` | cosign signature, build provenance and SBOM attestation |

No key or secret is involved. The signatures use the OIDC identity of the release workflow (keyless signing with Sigstore), and the signing event is recorded in the public transparency log.

Image tags: `1.2.3`, `1.2` and `1` (and `latest`) for a final release; a pre-release such as `1.0.0-rc8` only gets its own tag. Pin an exact version in production, or `1` if you want every compatible update.

The release notes are the matching section of [CHANGELOG.md](../CHANGELOG.md) (`contrib/release-notes.sh`). The release is refused when that section is missing or empty. A release that already exists keeps its notes; only its assets are replaced.

## Verify a binary

Download the binary, `SHA256SUMS` and `SHA256SUMS.sigstore.json` from the release, then:

```sh
TAG=v1.0.0
# 1. The checksums were signed by the release workflow of this repository.
cosign verify-blob \
  --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/WackEarl/approk/.github/workflows/release.yml@refs/tags/${TAG}" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  SHA256SUMS

# 2. The binary matches the signed checksums.
sha256sum --check --ignore-missing SHA256SUMS

# 3. Optional: the build provenance attestation (what built it, from which commit).
gh attestation verify "approk-${TAG}-linux-amd64" --repo WackEarl/approk
```

## Verify the image

```sh
IMAGE=ghcr.io/wackearl/approk:1.0.0
cosign verify "$IMAGE" \
  --certificate-identity "https://github.com/WackEarl/approk/.github/workflows/release.yml@refs/tags/v1.0.0" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

gh attestation verify "oci://$IMAGE" --repo WackEarl/approk
gh attestation verify "oci://$IMAGE" --repo WackEarl/approk --predicate-type https://spdx.dev/Document/v2.3
```

Use the image digest (`ghcr.io/wackearl/approk@sha256:…`) instead of a tag when you want the verified bytes and the deployed bytes to be certainly the same.

## For maintainers

- Pull requests run `goreleaser check` and a snapshot build (no signing, no publishing), so a broken release configuration shows up before a tag is pushed.
- The first image push creates the package on ghcr.io. Make it public once under the repository's package settings, so that `docker pull` works without a login.
- Release candidates and final releases follow the usual agreement: a final release needs the maintainer's explicit go.
