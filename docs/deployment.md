# Deployment Guide

## Docker

### Pull the image

```bash
docker pull ghcr.io/freema/codeforge:latest
```

All releases are published as multi-arch images (`linux/amd64`, `linux/arm64`) to [GitHub Container Registry](https://github.com/freema/codeforge/pkgs/container/codeforge).

### Run

```bash
docker run -d \
  -p 8080:8080 \
  -e CODEFORGE_REDIS__URL=redis://your-redis:6379 \
  -e CODEFORGE_SERVER__AUTH_TOKEN=your-secure-token \
  -e CODEFORGE_ENCRYPTION__KEY=$(openssl rand -base64 32) \
  -e CODEFORGE_WEBHOOKS__HMAC_SECRET=your-webhook-secret \
  -v /data/workspaces:/data/workspaces \
  ghcr.io/freema/codeforge:latest
```

### Docker Compose (Production)

A ready-to-use file is available at [`deployments/docker-compose.production.yaml`](../deployments/docker-compose.production.yaml):

```bash
cd deployments
export CODEFORGE_AUTH_TOKEN="your-secure-token"
export CODEFORGE_ENCRYPTION_KEY=$(openssl rand -base64 32)
docker compose -f docker-compose.production.yaml up -d
```

Or use this inline:

```yaml
services:
  codeforge:
    image: ghcr.io/freema/codeforge:latest
    restart: unless-stopped
    ports:
      - "8080:8080"
    environment:
      CODEFORGE_REDIS__URL: redis://redis:6379
      CODEFORGE_SERVER__AUTH_TOKEN: ${AUTH_TOKEN}
      CODEFORGE_ENCRYPTION__KEY: ${ENCRYPTION_KEY}
      CODEFORGE_WEBHOOKS__HMAC_SECRET: ${WEBHOOK_SECRET}
      CODEFORGE_WORKERS__CONCURRENCY: "5"
      CODEFORGE_LOGGING__LEVEL: info
      CODEFORGE_LOGGING__FORMAT: json
    volumes:
      - workspaces:/data/workspaces
    depends_on:
      redis:
        condition: service_healthy

  redis:
    image: redis:7-alpine
    restart: unless-stopped
    command: redis-server --requirepass ${REDIS_PASSWORD} --appendonly yes
    volumes:
      - redis-data:/data
    healthcheck:
      test: ["CMD", "redis-cli", "-a", "${REDIS_PASSWORD}", "ping"]
      interval: 5s
      timeout: 3s
      retries: 3

volumes:
  workspaces:
  redis-data:
```

### Pin a specific version

```bash
# Use a specific release instead of :latest
docker pull ghcr.io/freema/codeforge:v0.1.0
```

### Browser image (playwright tool)

The default image has no browser, so the built-in `playwright` tool fails there
when it first opens a page. Use `ghcr.io/freema/codeforge-browser` instead:
the same image plus Alpine's Chromium and a preinstalled `@playwright/mcp`.
It is about 870 MB larger, which is why it is opt-in.

```bash
cd deployments
docker compose -f docker-compose.production.yaml -f docker-compose.browser.yaml up -d
```

Build it locally with `task build:browser` (or
`docker build -f deployments/Dockerfile --target browser .`). A plain
`docker build` still produces the default image.

How it works:

- Playwright's bundled browsers are built for glibc and do not run on Alpine,
  so the image installs Alpine's `chromium` package and points
  `@playwright/mcp` at it with `PLAYWRIGHT_MCP_EXECUTABLE_PATH`. The pinned
  `@playwright/mcp` version is the `PLAYWRIGHT_MCP_VERSION` build arg;
  Chromium follows the Alpine release of `node:22-alpine`.
- `npx` asks the npm registry even for a package that is installed
  globally. When a stdio tool's package is installed globally in the image,
  CodeForge starts its executable directly instead of `npx -y <package>`, so
  the playwright tool works without registry egress. In the default image the
  tool still goes through `npx`.
- The browser settings are environment variables baked into the image
  (`PLAYWRIGHT_MCP_HEADLESS=true`, `PLAYWRIGHT_MCP_ISOLATED=true` so parallel
  sessions do not fight over one profile, `PLAYWRIGHT_MCP_OUTPUT_DIR=/tmp/playwright-mcp`
  so snapshots and screenshots do not land in the session's repository).
  `PLAYWRIGHT_*` variables pass the CLI environment allowlist, so any other
  [`@playwright/mcp` option](https://github.com/microsoft/playwright-mcp#configuration)
  can be set on the container the same way.

**Sandbox trade-off.** The image sets `PLAYWRIGHT_MCP_SANDBOX=false`, which
launches Chromium with `--no-sandbox`. Chromium's sandbox needs unprivileged
user namespaces, which Docker's default seccomp profile does not allow, and
Chromium does not start with the sandbox on there. Without it, a compromised
renderer runs with the rights of the `codeforge` user inside the container. That
is the same boundary the AI CLI already has (see
[Isolation and untrusted code](#isolation-and-untrusted-code)), so it adds no
new privilege, but do not point sessions at pages you would not let that user
run code from. If your host and runtime allow unprivileged user namespaces in
the container, try `PLAYWRIGHT_MCP_SANDBOX=true` and check that a session can
still open a page; on Docker Desktop it fails even with `seccomp=unconfined`.

## Kubernetes

### Deployment

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: codeforge
spec:
  replicas: 1
  selector:
    matchLabels:
      app: codeforge
  template:
    metadata:
      labels:
        app: codeforge
      annotations:
        prometheus.io/scrape: "true"
        prometheus.io/port: "8080"
        prometheus.io/path: "/metrics"
    spec:
      containers:
        - name: codeforge
          image: ghcr.io/freema/codeforge:latest
          ports:
            - containerPort: 8080
          env:
            - name: CODEFORGE_REDIS__URL
              valueFrom:
                secretKeyRef:
                  name: codeforge-secrets
                  key: redis-url
            - name: CODEFORGE_SERVER__AUTH_TOKEN
              valueFrom:
                secretKeyRef:
                  name: codeforge-secrets
                  key: auth-token
            - name: CODEFORGE_ENCRYPTION__KEY
              valueFrom:
                secretKeyRef:
                  name: codeforge-secrets
                  key: encryption-key
          volumeMounts:
            - name: workspaces
              mountPath: /data/workspaces
          livenessProbe:
            httpGet:
              path: /health
              port: 8080
            initialDelaySeconds: 10
            periodSeconds: 30
          readinessProbe:
            httpGet:
              path: /ready
              port: 8080
            initialDelaySeconds: 5
            periodSeconds: 10
          resources:
            requests:
              cpu: 500m
              memory: 512Mi
            limits:
              cpu: 2000m
              memory: 2Gi
      volumes:
        - name: workspaces
          persistentVolumeClaim:
            claimName: codeforge-workspaces
```

### Service

```yaml
apiVersion: v1
kind: Service
metadata:
  name: codeforge
spec:
  selector:
    app: codeforge
  ports:
    - port: 8080
      targetPort: 8080
```

## Security Considerations

- **Auth token**: Use a strong, random token (32+ characters)
- **Encryption key**: Must be exactly 32 bytes, base64-encoded
- **Redis**: Use password auth and TLS in production
- **Network**: Keep Redis and CodeForge on a private network
- **Workspaces**: The workspace volume contains cloned repositories; restrict access
- **Non-root**: The Docker image runs as the `codeforge` user (non-root)
- **Webhook secrets**: Use a strong HMAC secret for callback verification

### Isolation and untrusted code

Be clear-eyed about the current isolation model: **the AI CLI runs in the same
container as the server**, dropped to a non-root user, over a checked-out
branch. Running a session over a repository means executing whatever that
repository's code and build scripts do, plus whatever the AI decides to run —
with approvals disabled. There is no per-session container, VM, or network
policy yet.

What CodeForge does to contain this today:

- The CLI subprocess gets an **allowlisted environment**, not the server's. The
  encryption key, operator token, webhook secrets, and Redis URL never cross
  into the session (`internal/tool/runner/env.go`).
- Git credentials are used via short-lived `GIT_ASKPASS` scripts that are
  removed before the CLI starts; tokens are never in the URL or `.git/config`,
  and the script answers only for the host the session was cloned from.
- Git commands the server runs in a workspace rebuild `.git/config` from an
  allowlist, pin the settings that run programs on the command line, get an
  allowlisted environment, and ignore the global git config (`~/.gitconfig`),
  which the CLI could otherwise write. Configure TLS trust for a self-hosted
  instance with `GIT_SSL_CAINFO` / `SSL_CERT_FILE` or the root-owned
  `/etc/gitconfig`, not `~/.gitconfig`.
- Webhook-triggered work from authors without write access is **off by
  default** (`code_review.allow_untrusted_authors`) — see
  [Configuration](configuration.md#who-can-trigger-a-webhook-review).

What it does not do (yet): isolate sessions from each other, from the SQLite
database on the shared filesystem, or from the network. Until per-session
isolation lands, run CodeForge only against repositories where everyone with
push or PR access is trusted, on a host you treat as part of that trust
domain.

## Monitoring

### Prometheus

Scrape the `/metrics` endpoint. Key metrics to alert on:

- `codeforge_tasks_in_progress` > worker count (queue backing up)
- `codeforge_queue_depth` > threshold (tasks waiting)
- `codeforge_http_requests_total{status="500"}` increasing (errors)

### Tracing

Enable OpenTelemetry tracing with an OTLP-compatible collector (Jaeger, Grafana Tempo, etc.):

```bash
CODEFORGE_TRACING__ENABLED=true
CODEFORGE_TRACING__ENDPOINT=your-collector:4318
CODEFORGE_TRACING__SAMPLING_RATE=0.1
```
