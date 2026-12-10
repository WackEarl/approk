# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/approk ./cmd/approk

FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
# approk starts as root inside the container so that it can run scripts of
# the script executor as the unprivileged user approk-run (sandbox.run_as).
# Scripts never get root: see docs/deployment.md for the capability set.
# /data, /archive and /actions are private to approk (0700). The script user
# only gets /work (0711: searchable, not listable), the work root of the
# "local" executor (work_dir: /work in the example configurations).
RUN apk add --no-cache bash openssh-client shellcheck python3 ca-certificates tzdata coreutils \
 && addgroup -S -g 10001 approk-run && adduser -S -D -H -u 10001 -G approk-run -h /nonexistent -s /sbin/nologin approk-run \
 && mkdir -p /data /actions /archive /config /work \
 && chmod 0700 /data /archive /actions && chmod 0711 /work
COPY --from=build /out/approk /usr/local/bin/approk
COPY contrib/approk-wrapper.sh /usr/local/share/approk/approk-wrapper.sh
ENV APPROK_CONFIG=/config/config.yaml
VOLUME ["/data", "/archive", "/work"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8080/livez >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/approk"]
CMD ["serve"]
