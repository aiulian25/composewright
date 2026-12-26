# syntax=docker/dockerfile:1
# The whole app in one image: the static composewright binary and the static
# docker CLI and compose plugin it validates stacks with, on distroless as
# uid 65532, with /data as the only volume. The Go stage runs on the build
# machine and cross-compiles, so a multi-platform build needs no emulation.
# Every base image is pinned by digest.

FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev COMMIT=none DATE=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY web web
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false \
      -ldflags "-s -w -X main.version=$VERSION -X main.commit=$COMMIT -X main.date=$DATE" \
      -o /out/composewright ./cmd/composewright \
 && mkdir -m 0700 /out/data

FROM docker.io/library/docker:29.10.2-cli@sha256:cc8dfc3346c62e18fef4a763004e6a4a09edbe23c2796b5a531bc416fea27439 AS docker

# Upstream Compose 5.7.0 still bundles vulnerable x/net, OpenTelemetry and
# compression modules. Rebuild its checksum-pinned source with patched ones.
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS compose
WORKDIR /fetch-compose
RUN go mod download -json github.com/docker/compose/v5@v5.7.0 > source.json \
 && grep -F '"Sum": "h1:nRBxm4HkCFo8Bgb49o6xdhnJ0nl1eGb1H0FAb/ExldE="' source.json \
 && cp -a /go/pkg/mod/github.com/docker/compose/v5@v5.7.0 /compose \
 && chmod u+w /compose/go.mod /compose/go.sum
WORKDIR /compose
RUN go mod edit -require=golang.org/x/net@v0.64.0 -require=github.com/klauspost/compress@v1.20.2 \
      -require=go.opentelemetry.io/otel@v1.47.0 -require=go.opentelemetry.io/otel/sdk@v1.47.0 \
      -require=go.opentelemetry.io/otel/trace@v1.47.0 -require=go.opentelemetry.io/otel/metric@v1.47.0 \
 && go mod download golang.org/x/net github.com/klauspost/compress go.opentelemetry.io/otel go.opentelemetry.io/otel/sdk \
      go.opentelemetry.io/otel/trace go.opentelemetry.io/otel/metric
ARG TARGETOS TARGETARCH
RUN mkdir -p /out \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=mod -trimpath -buildvcs=false \
      -tags e2e -ldflags "-s -w -X github.com/docker/compose/v5/internal.Version=v5.7.0-composewright.2" \
      -o /out/docker-compose ./cmd

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
ARG VERSION=dev
LABEL org.opencontainers.image.title="composewright" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.licenses="MIT" \
      io.composewright.compose.version="5.7.0-composewright.2" \
      org.opencontainers.image.source="https://github.com/aiulian25/composewright"
COPY --from=build /out/composewright /usr/bin/composewright
COPY --from=docker /usr/local/bin/docker /usr/local/bin/docker
COPY --from=compose /out/docker-compose /usr/local/libexec/docker/cli-plugins/docker-compose
# composewright refuses a data directory that is not 0700 and its own, so the
# volume starts out that way.
COPY --from=build --chown=65532:65532 --chmod=0700 /out/data /data
ENV COMPOSEWRIGHT_DATA_DIR=/data COMPOSEWRIGHT_CONFIG=/data/config.yaml DOCKER_CONFIG=/tmp/docker COMPOSEWRIGHT_RUN_AS=65532:65532
# It starts as root only to make a folder Docker created for /data its own and
# to join the Docker socket's group, then runs as COMPOSEWRIGHT_RUN_AS with no
# capabilities.
USER 0:0
VOLUME ["/data"]
EXPOSE 8484
# The image has no shell or curl, so the binary asks its own web UI.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/usr/bin/composewright", "healthcheck"]
ENTRYPOINT ["/usr/bin/composewright"]
CMD ["serve", "--init", "--listen", "0.0.0.0:8484"]
