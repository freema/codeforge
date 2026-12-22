# Deployment Guide

## Docker

### Pull the image

```bash
docker pull ghcr.io/freema/codeforge:latest
```

Releases are published as `linux/amd64` images to [GitHub Container Registry](https://github.com/freema/codeforge/pkgs/container/codeforge). There is no `linux/arm64` image yet; on ARM hosts build the image from source (`deployments/Dockerfile`). `:latest` points at the most recent release.

### Run

Generate the encryption key **once** and keep it somewhere safe (a password
manager, your secrets store). It encrypts the stored provider tokens and API
keys; if it is lost or changes, they cannot be decrypted and have to be entered
again.

```bash
openssl rand -base64 32   # run once, store the output as CODEFORGE_ENCRYPTION__KEY
```

```bash
docker run -d \
  -p 8080:8080 \
  -e CODEFORGE_REDIS__URL=redis://:your-redis-password@your-redis:6379 \
  -e CODEFORGE_SERVER__AUTH_TOKEN=your-secure-token \
  -e CODEFORGE_ENCRYPTION__KEY=your-stored-encryption-key \
  -e CODEFORGE_WEBHOOKS__HMAC_SECRET=your-webhook-secret \
  -v codeforge-data:/data \
  ghcr.io/freema/codeforge:latest
```

Mount the whole `/data` directory, not only `/data/workspaces`. The SQLite
database (`/data/codeforge.db`: registered keys, sessions, settings, history)
lives next to the workspaces; with only the workspaces mounted it is lost
whenever the container is recreated. The image runs as UID 1000, so a host
directory used instead of a named volume must be writable by that user.

### Docker Compose (Production)

A ready-to-use file is available at [`deployments/docker-compose.production.yaml`](../deployments/docker-compose.production.yaml):

```bash
cd deployments
export CODEFORGE_AUTH_TOKEN="your-secure-token"
export CODEFORGE_ENCRYPTION_KEY="your-stored-encryption-key"   # generated once, see above
export REDIS_PASSWORD="your-redis-password"
export CODEFORGE_VERSION="v1.1.8"                              # optional, defaults to latest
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
      CODEFORGE_REDIS__URL: redis://:${REDIS_PASSWORD}@redis:6379
      CODEFORGE_SERVER__AUTH_TOKEN: ${AUTH_TOKEN}
      CODEFORGE_ENCRYPTION__KEY: ${ENCRYPTION_KEY}
      CODEFORGE_WEBHOOKS__HMAC_SECRET: ${WEBHOOK_SECRET}
      CODEFORGE_WORKERS__CONCURRENCY: "5"
      CODEFORGE_LOGGING__LEVEL: info
      CODEFORGE_LOGGING__FORMAT: json
    volumes:
      - codeforge-data:/data   # SQLite database and workspaces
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
  codeforge-data:
  redis-data:
```

`REDIS_PASSWORD` must be set (and must not contain characters that need
escaping in a URL): Redis is started with `--requirepass`, and the same
password is part of `CODEFORGE_REDIS__URL`.

### Pin a specific version

```bash
# Use a specific release instead of :latest
docker pull ghcr.io/freema/codeforge:v1.1.8
```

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
      securityContext:
        fsGroup: 1000   # the image runs as UID/GID 1000 and must be able to write /data
      containers:
        - name: codeforge
          image: ghcr.io/freema/codeforge:v1.1.8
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
            - name: data
              mountPath: /data   # SQLite database and workspaces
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
        - name: data
          persistentVolumeClaim:
            claimName: codeforge-data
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
- **Encryption key**: Must be exactly 32 bytes, base64-encoded. Generate it once and store it; without it the stored credentials cannot be decrypted
- **Redis**: Always set a password (the AI CLI can reach Redis over the network, see below); use TLS in production
- **Network**: Keep Redis and CodeForge on a private network
- **Data volume**: `/data` contains the SQLite database and the cloned repositories; restrict access and back it up
- **Non-root**: The Docker image runs as the `codeforge` user (non-root)
- **Webhook secrets**: Use a strong HMAC secret for callback verification

### Isolation and untrusted code

Be clear-eyed about the current isolation model: **the AI CLI runs in the same
container as the server and, in the published image, as the same non-root user
(UID 1000)**, over a checked-out branch. There is no privilege boundary between
the two processes. Running a session over a repository means executing whatever that
repository's code and build scripts do, plus whatever the AI decides to run —
with approvals disabled. There is no per-session container, VM, or network
policy yet.

What CodeForge does to contain this today:

- The CLI subprocess is started with an **allowlisted environment**, not the
  server's: the encryption key, operator token, webhook secrets, and Redis URL
  are not passed to it (`internal/tool/runner/env.go`).
- On Linux the server marks its own process as non-dumpable at start, so a
  process with the same UID cannot read the server's environment or memory
  through `/proc` or attach to it with ptrace (`internal/hardening`). Without
  this the allowlist above would be moot, because both processes share a UID.
  If the call fails the server logs a warning and keeps running.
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
database on the shared filesystem, or from the network. Concretely, code run
by the CLI can read and modify `/data/codeforge.db` (provider tokens and
API keys are encrypted there; session content, settings and MCP server
configuration are not) and other sessions'
workspaces, and can connect to Redis and anything else the container can
reach. A Redis password keeps it out of Redis, because the Redis URL is not in
its environment. Until per-session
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
