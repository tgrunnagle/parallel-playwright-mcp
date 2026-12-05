# Build stage - compile Go binary and Playwright CLI
# Runs on the build machine's own platform and cross-compiles for the target,
# so a multi-arch build (linux/amd64 + linux/arm64) only emulates the runtime
# stage, not the Go compiler.
# Both base images are pinned by their multi-platform index digest beside the
# tag, so a patched base arrives as a Dependabot pull request rather than
# silently on rebuild.
FROM --platform=$BUILDPLATFORM golang:1.26-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS builder

ARG TARGETOS
ARG TARGETARCH

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN export CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH && \
    go build -o playwright-mcp-server ./cmd/server && \
    go build -o playwright-cli github.com/mxschmitt/playwright-go/cmd/playwright

# Runtime stage - minimal image with Playwright browsers
FROM ubuntu:24.04@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391

# Install ca-certificates, Playwright browsers, and their system dependencies.
# The playwright-cli binary (built from the project's pinned playwright-go version)
# ensures browser versions match the library expectations.
COPY --from=builder /build/playwright-cli /usr/local/bin/playwright
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl && \
    playwright install --with-deps && \
    rm /usr/local/bin/playwright && \
    apt-get clean && \
    rm -rf /var/lib/apt/lists/*

# Create non-root user and copy Playwright driver + browsers to its home
RUN useradd -r -m -s /usr/sbin/nologin mcpuser && \
    mkdir -p /home/mcpuser/.cache && \
    cp -r /root/.cache/ms-playwright /root/.cache/ms-playwright-go /home/mcpuser/.cache/ && \
    chown -R mcpuser:mcpuser /home/mcpuser/.cache

WORKDIR /app

# Copy server binary and default config
COPY --from=builder /build/playwright-mcp-server .
COPY config.yaml .
RUN chown -R mcpuser:mcpuser /app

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
