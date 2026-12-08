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
RUN apk add --no-cache bash openssh-client shellcheck python3 ca-certificates tzdata coreutils \
 && addgroup -S approk && adduser -S -G approk -h /data approk \
 && mkdir -p /data /actions /archive /config \
 && chown approk:approk /data /actions /archive
COPY --from=build /out/approk /usr/local/bin/approk
COPY contrib/approk-wrapper.sh /usr/local/share/approk/approk-wrapper.sh
USER approk
ENV APPROK_CONFIG=/config/config.yaml
VOLUME ["/data", "/archive"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/approk"]
CMD ["serve"]
