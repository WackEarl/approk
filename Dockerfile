# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=
ARG DATE=
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" -o /out/approk ./cmd/approk

FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
# approk runs as the fixed non-root user 65532:65532. Scripts of the script
# executor then run as that same user, and Landlock keeps them away from
# approk's files. To run scripts as the separate unprivileged user
# approk-run (sandbox.run_as), start the container as root (--user 0:0):
# only root can switch the user of a script. See docs/deployment.md.
# /data, /archive and /actions are private to approk (0700) and belong to
# 65532. /work (0711: searchable, not listable) is the work root of the
# "local" executor (work_dir: /work in the example configurations).
RUN apk add --no-cache bash openssh-client shellcheck python3 ca-certificates tzdata coreutils \
 && addgroup -S -g 10001 approk-run && adduser -S -D -H -u 10001 -G approk-run -h /nonexistent -s /sbin/nologin approk-run \
 && addgroup -S -g 65532 approk && adduser -S -D -H -u 65532 -G approk -h /nonexistent -s /sbin/nologin approk \
 && mkdir -p /data /actions /archive /config /work \
 && chown 65532:65532 /data /actions /archive /work \
 && chmod 0700 /data /archive /actions && chmod 0711 /work
COPY --from=build /out/approk /usr/local/bin/approk
COPY contrib/approk-wrapper.sh /usr/local/share/approk/approk-wrapper.sh
ENV APPROK_CONFIG=/config/config.yaml
VOLUME ["/data", "/archive", "/work"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8080/livez >/dev/null || exit 1
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/approk"]
CMD ["serve"]
