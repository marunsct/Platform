# SPDX-License-Identifier: Apache-2.0
# The sample app on this checkout's Go SDK. From the repository's root: docker build -f examples/go/Dockerfile .
FROM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY sdk/go sdk/go
COPY examples/go examples/go
RUN cd examples/go && CGO_ENABLED=0 go build -trimpath -o /notes .

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /notes /notes
ENV ADDR=:6011
EXPOSE 6011
USER 65532:65532
ENTRYPOINT ["/notes"]
