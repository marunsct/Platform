# SPDX-License-Identifier: Apache-2.0
# matura and matura-conformance for pipelines, from the binaries scripts/release/build-cli.sh made: the build context
# is that script's output directory.
#
#   docker buildx build -f scripts/release/cli.Dockerfile --build-arg VERSION=<version> <output directory>
#   docker run --rm ghcr.io/<owner>/matura-cli:<version> check
#   docker run --rm --entrypoint /usr/local/bin/matura-conformance ghcr.io/<owner>/matura-cli:<version> …
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
# TARGETARCH comes from BuildKit
ARG TARGETARCH VERSION
COPY --chmod=0755 matura-${VERSION}-linux-${TARGETARCH} /usr/local/bin/matura
COPY --chmod=0755 matura-conformance-${VERSION}-linux-${TARGETARCH} /usr/local/bin/matura-conformance
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/matura"]
