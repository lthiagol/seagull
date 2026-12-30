# seagull serve in a container. Build from the repo root: make image
# Go cross-compiles on the build machine; the final stage runs nothing, so
# another PLATFORM needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /seagull ./cmd/seagull

# docker, compose, buildx, git and ssh.
FROM docker:29-cli
COPY --from=build /seagull /usr/local/bin/seagull
# serve then checks that its folders have the same path on the host.
ENV SEAGULL_CONTAINER=1
# Not the base image's entrypoint: it can point DOCKER_HOST elsewhere.
ENTRYPOINT ["seagull"]
CMD ["serve"]
