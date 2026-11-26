# SPDX-License-Identifier: Apache-2.0
# maturad: static binary on a distroless base
# the build runs on the builder's own platform and cross-compiles, so a multi-arch build needs no emulation
FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# TARGETOS and TARGETARCH come from BuildKit; a release passes VERSION and COMMIT (see `maturad version`)
ARG TARGETOS TARGETARCH VERSION COMMIT
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -buildvcs=false -trimpath -o /maturad \
    -ldflags="-s -w -X github.com/marunsct/Platform/internal/version.Version=$VERSION -X github.com/marunsct/Platform/internal/version.Commit=$COMMIT" \
    ./cmd/maturad

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /maturad /maturad
EXPOSE 6001
# distroless "nonroot", by number so that Kubernetes' runAsNonRoot can check it
USER 65532:65532
ENTRYPOINT ["/maturad"]
