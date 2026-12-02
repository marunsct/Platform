# The test tools of scripts/e2e.sh: matura-mockidp (the image runs it) and matura-conformance (copied out of it).
#   docker build -f e2e/tools.Dockerfile .
FROM golang:1.27.4@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/matura-mockidp ./cmd/matura-conformance

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/ /
USER 65532:65532
ENTRYPOINT ["/matura-mockidp"]
