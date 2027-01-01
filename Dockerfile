# syntax=docker/dockerfile:1
# docker build -t packwright:local .

FROM --platform=$BUILDPLATFORM node:24-trixie-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --ignore-scripts
COPY web ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=${VERSION}" -o /out/packwright ./cmd/packwright

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/packwright /usr/local/bin/packwright
COPY --chmod=0755 deploy/entrypoint.sh /usr/local/bin/entrypoint.sh
COPY LICENSE /usr/share/doc/packwright/LICENSE
LABEL org.opencontainers.image.title="Packwright" \
      org.opencontainers.image.source="https://github.com/KRDucky/xdcc-core" \
      org.opencontainers.image.licenses="GPL-3.0-or-later"
ENV HOME=/config
VOLUME /config
EXPOSE 5510
HEALTHCHECK --interval=30s --timeout=10s --start-period=20s CMD ["packwright", "-healthcheck"]
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
CMD ["packwright"]
