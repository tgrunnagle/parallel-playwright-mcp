# Build stage - compile Go binary and Playwright CLI
# Runs on the build machine's own platform and cross-compiles for the target,
# so a multi-arch build (linux/amd64 + linux/arm64) only emulates the runtime
# stage, not the Go compiler.
# Both base images are pinned by their multi-platform index digest beside the
# tag, so a new base arrives as a Dependabot pull request rather than silently
# on rebuild. The runtime stage still runs apt-get upgrade, so every build
# takes the Ubuntu security fixes published since that base image (a fixed
# CVE fails the release scan in release-artifacts.yml until it is installed).
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS builder

ARG TARGETOS
ARG TARGETARCH
# The version the server reports (main.serverVersion); release-artifacts.yml
# passes the released version, without a leading "v".
ARG VERSION=dev

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN export CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH && \
    go build -trimpath -ldflags "-s -w -X main.serverVersion=${VERSION}" -o playwright-mcp-server ./cmd/server && \
    go build -o playwright-cli github.com/mxschmitt/playwright-go/cmd/playwright

# Runtime stage - minimal image with Playwright browsers
FROM ubuntu:24.04@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391

# The browser engines the image installs, space- or comma-separated: chromium,
# firefox, webkit. Only Chromium by default, the server's default
# browser.enabledTypes; serving Firefox or WebKit needs a rebuild with
# --build-arg PLAYWRIGHT_BROWSERS="chromium firefox webkit".
ARG PLAYWRIGHT_BROWSERS=chromium

# The Playwright driver and browsers live under /opt, owned by root, so the
# uid the browsers run as cannot replace them. playwright-go reads
# PLAYWRIGHT_DRIVER_PATH as the driver directory itself, and the driver reads
# PLAYWRIGHT_BROWSERS_PATH; both stay set for the server.
ENV PLAYWRIGHT_DRIVER_PATH=/opt/playwright/driver \
    PLAYWRIGHT_BROWSERS_PATH=/opt/playwright/browsers

# Install ca-certificates, Xvfb and xauth, the Playwright driver and
# browsers, and the browsers' system dependencies. With browser.headless
# false (MCP_BROWSER_HEADLESS=false) the server starts an Xvfb display for
# each browser process, whose socket and cookie it keeps on the /tmp
# tmpfs; the image's default stays headless. The playwright-cli binary
# (built from the project's pinned playwright-go version) ensures browser
# versions match the library expectations. The driver installs node
# executable by its owner only, so everything under /opt/playwright is made
# readable, and executable where it already is, by every user.
COPY --from=builder /build/playwright-cli /usr/local/bin/playwright
RUN apt-get update && \
    apt-get upgrade -y --no-install-recommends && \
    apt-get install -y --no-install-recommends ca-certificates curl xvfb xauth && \
    playwright install --with-deps $(echo "$PLAYWRIGHT_BROWSERS" | tr ',' ' ') && \
    chmod -R a+rX /opt/playwright && \
    rm /usr/local/bin/playwright && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# The non-root user the server and browsers run as, with a fixed uid and gid
# so a tmpfs can name them (--tmpfs /home/mcpuser:...,uid=10001,gid=10001).
# It owns only the profile directory, which a volume can be mounted over
# (MCP_PROFILE_DIR stays unset, so profiles are off until one is).
RUN groupadd --system --gid 10001 mcpuser && \
    useradd --system --uid 10001 --gid 10001 --create-home --home-dir /home/mcpuser \
        --shell /usr/sbin/nologin mcpuser && \
    install -d -o mcpuser -g mcpuser -m 0700 /var/lib/playwright-mcp/profiles

WORKDIR /app

# Copy the server binary, the default config, and the seccomp profile Chromium's
# sandbox needs (read it out with: docker run --rm --entrypoint cat <image>
# /app/seccomp-chromium.json). All stay owned by root.
COPY --from=builder /build/playwright-mcp-server .
COPY config.yaml .
COPY docker/seccomp-chromium.json .

USER mcpuser

# Override at runtime with -e MCP_CONFIG_PATH=/custom/config.yaml
ENV MCP_CONFIG_PATH=/app/config.yaml
# Bind to all interfaces so the server is accessible outside the container
ENV MCP_HOST=0.0.0.0
# Default port; override at runtime with -e MCP_PORT=<port>
ENV MCP_PORT=3000

EXPOSE ${MCP_PORT}

# /health answers 503 while a browser engine is unresponsive. Docker only
# reports the state; to restart on it, set MCP_EXIT_WHEN_UNRESPONSIVE=true and
# run with a restart policy (see README "Health and restarts").
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD curl -fsS "http://127.0.0.1:${MCP_PORT}/health" > /dev/null || exit 1

CMD ["./playwright-mcp-server"]
