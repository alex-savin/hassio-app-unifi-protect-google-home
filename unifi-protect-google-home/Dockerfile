# syntax=docker/dockerfile:1
# The CI builder (home-assistant/builder/actions/build-image) does not read
# build.yaml and passes no BUILD_FROM, so this default is the base image every
# published image actually uses: the multi-arch base, resolved to the native
# runner's platform. Bump it together with build.yaml. Declared before the
# first FROM so it is global — an ARG between stages would be scoped to the
# build stage and leave the runtime FROM blank.
ARG BUILD_FROM=ghcr.io/home-assistant/base:3.24

# ---------------------------------------------------------------------------
# Build stage: compile the Go bridge as a static, stripped binary.
# ---------------------------------------------------------------------------
FROM golang:1.27-alpine AS build
WORKDIR /src

# Cache dependencies separately from source.
COPY go.mod go.sum ./
RUN go mod download

# CGO disabled so the binary runs on the bare HA base image without glibc/musl
# headaches. -trimpath strips local paths; -s -w drops the symbol table and
# DWARF for a smaller image.
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/bridge ./cmd/bridge

# ---------------------------------------------------------------------------
# Runtime stage: Home Assistant per-arch base image (provides s6-overlay,
# bashio, and the Alpine userland).
# ---------------------------------------------------------------------------
# hadolint ignore=DL3006
FROM ${BUILD_FROM}

# Build-args populated by the home-assistant/builder/actions/build-image action.
ARG BUILD_ARCH
ARG BUILD_DATE
ARG BUILD_DESCRIPTION="Bridge UniFi Protect cameras to Google Home via WebRTC."
ARG BUILD_NAME="UniFi Protect → Google Home"
ARG BUILD_REF
ARG BUILD_REPOSITORY="alex-savin/hassio-app-unifi-protect-google-home"
ARG BUILD_VERSION="dev"

LABEL \
    io.hass.name="${BUILD_NAME}" \
    io.hass.description="${BUILD_DESCRIPTION}" \
    io.hass.arch="${BUILD_ARCH}" \
    io.hass.type="addon" \
    io.hass.version="${BUILD_VERSION}" \
    io.hass.url="https://github.com/${BUILD_REPOSITORY}" \
    org.opencontainers.image.title="${BUILD_NAME}" \
    org.opencontainers.image.description="${BUILD_DESCRIPTION}" \
    org.opencontainers.image.source="https://github.com/${BUILD_REPOSITORY}" \
    org.opencontainers.image.url="https://github.com/${BUILD_REPOSITORY}" \
    org.opencontainers.image.revision="${BUILD_REF}" \
    org.opencontainers.image.version="${BUILD_VERSION}" \
    org.opencontainers.image.created="${BUILD_DATE}" \
    org.opencontainers.image.licenses="MIT"

# Copy the bridge binary and the S6 service tree (run / finish).
COPY --from=build /out/bridge /usr/local/bin/bridge
COPY rootfs /

# The public bridge serves /healthz on 8099 once configured; in setup-only
# mode (no valid config yet) only the ingress setup UI on 8100 is up, so
# probe both — a half-configured add-on must not flap as unhealthy.
HEALTHCHECK --interval=60s --timeout=10s --start-period=60s --retries=3 \
    CMD ["/bin/sh", "-c", "curl -fs http://127.0.0.1:8099/healthz || curl -fs http://127.0.0.1:8100/ || exit 1"]

# S6-overlay (provided by the HA base image) supervises /etc/services.d/*; no CMD needed.
