# Stage 1: Build
FROM golang:1.27-alpine AS builder
ARG VERSION=dev
RUN apk add --no-cache git
WORKDIR /build
COPY go.mod go.sum* ./
RUN go mod download 2>/dev/null || true
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w -X main.version=${VERSION}" -o codeforge ./cmd/codeforge

# Stage 2: Runtime base shared by the default and the browser image
# node:22-alpine, not alpine + apk nodejs: Alpine's nodejs package lags behind Node.js security releases
FROM node:22-alpine AS runtime
ARG CLAUDE_CODE_VERSION=2.1.215
ARG CODEX_VERSION=0.104.0
# bash: the claude CLI Bash tool refuses to run without a POSIX shell beyond busybox
RUN apk add --no-cache git ca-certificates tzdata wget coreutils bash \
    && npm install -g @anthropic-ai/claude-code@${CLAUDE_CODE_VERSION} \
    && npm install -g @openai/codex@${CODEX_VERSION} \
    # codeforge keeps UID/GID 1000 (the alpine image's): existing /data volumes are owned by it
    && deluser --remove-home node \
    && addgroup -g 1000 codeforge \
    && adduser -D -u 1000 -G codeforge -h /home/codeforge codeforge \
    && mkdir -p /data/workspaces \
    && chown -R codeforge:codeforge /data
# NOTE: cursor-agent (cli=cursor) is intentionally NOT bundled here — Cursor ships a
# shell installer (https://cursor.com/install), not an npm package, so it can't be
# pinned/installed like the others. Provide it in a derived image or via the official
# installer. The Cursor runner is fully wired and works once cursor-agent is on PATH.

USER codeforge
WORKDIR /home/codeforge

EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s \
    CMD wget -qO- http://localhost:8080/health || exit 1

ENTRYPOINT ["codeforge"]

# Stage 3 (opt-in, --target browser): ghcr.io/freema/codeforge-browser for the playwright tool
# Playwright's bundled browsers are glibc-only, so @playwright/mcp drives Alpine's chromium via PLAYWRIGHT_MCP_EXECUTABLE_PATH
FROM runtime AS browser
ARG PLAYWRIGHT_MCP_VERSION=0.0.88
USER root
RUN apk add --no-cache chromium font-liberation \
    && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install -g @playwright/mcp@${PLAYWRIGHT_MCP_VERSION} \
    && npm cache clean --force
# PLAYWRIGHT_MCP_SANDBOX=false: Docker's default seccomp profile blocks the user namespaces Chromium's sandbox needs
# PLAYWRIGHT_MCP_ISOLATED=true: a shared on-disk profile can only be opened by one browser, parallel sessions would collide
# PLAYWRIGHT_MCP_OUTPUT_DIR: the default .playwright-mcp/ lands in the session's repo and would end up in its commits
ENV PLAYWRIGHT_MCP_EXECUTABLE_PATH=/usr/bin/chromium-browser \
    PLAYWRIGHT_MCP_HEADLESS=true \
    PLAYWRIGHT_MCP_SANDBOX=false \
    PLAYWRIGHT_MCP_ISOLATED=true \
    PLAYWRIGHT_MCP_OUTPUT_DIR=/tmp/playwright-mcp
USER codeforge
COPY --from=builder /build/codeforge /usr/local/bin/

# Default target: keep last so a plain `docker build` produces the image without a browser
FROM runtime
COPY --from=builder /build/codeforge /usr/local/bin/
