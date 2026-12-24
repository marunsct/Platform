# The test tools of scripts/e2e.sh: matura-mockidp (the image runs it), matura-conformance and matura
# (copied out of it).
#   docker build -f e2e/tools.Dockerfile .
FROM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/matura-mockidp ./cmd/matura-conformance ./cmd/matura

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/ /
USER 65532:65532
ENTRYPOINT ["/matura-mockidp"]
