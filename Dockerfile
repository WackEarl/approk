# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/approk ./cmd/approk

FROM alpine:3.25.0
# approk starts as root inside the container so that it can run scripts of
# the script executor as the unprivileged user approk-run (sandbox.run_as).
# Scripts never get root: see docs/deployment.md for the capability set.
RUN apk add --no-cache bash openssh-client shellcheck python3 ca-certificates tzdata coreutils \
 && addgroup -S -g 10001 approk-run && adduser -S -D -H -u 10001 -G approk-run -h /nonexistent -s /sbin/nologin approk-run \
 && mkdir -p /data /actions /archive /config \
 && chmod 0711 /data && chmod 0700 /archive /actions
COPY --from=build /out/approk /usr/local/bin/approk
COPY contrib/approk-wrapper.sh /usr/local/share/approk/approk-wrapper.sh
ENV APPROK_CONFIG=/config/config.yaml
VOLUME ["/data", "/archive"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/approk"]
CMD ["serve"]
