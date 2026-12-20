# Architecture

## System Overview

CodeForge is a Go HTTP server that orchestrates AI-powered code work over git repositories. A session is a **stateful work unit over a repo** — not a one-shot job. Each session tracks its workspace, conversation history (multi-turn), review results, and PR state.

The system receives session requests via REST API, clones repositories, runs AI CLI tools against them, streams progress in real time, and supports human-in-the-loop actions: review, instruct, create PR, post review comments. It handles automated PR reviews via webhooks, multiple CLI runners (Claude Code, Codex), and a tool system for extending AI capabilities.

```
Client (ScopeBot / curl)
    │
    ├── POST /sessions ───▶ ┌──────────────┐     ┌──────────────┐
    │                       │  HTTP Server │────▶│  Redis Queue  │
    │                       │  (Chi)       │     │  (BLPOP)      │
    │                       └──────┬───────┘     └──────┬───────┘
    │                              │                     │
    │                              │               ┌─────▼───────┐
    └─ GET /sessions/{id}/stream ▶ │               │ Worker Pool │
                                   │               │ (N workers) │
                    ┌──────────────┘               └──────┬──────┘
                    ▼                                      │
             ┌──────────────┐             ┌───────────────┼───────────────┐
             │  SSE Handler │◀── Pub/Sub ─┤               │               │
             │  (stream.go) │             ▼               ▼               ▼
             └──────────────┘       ┌──────────┐   ┌──────────┐   ┌──────────┐
                                    │ Git Clone│   │ CLI Run  │   │ Webhook  │
                                    │          │   │(Claude/  │   │ Callback │
                                    └──────────┘   │ Codex)   │   └──────────┘
                                                   └──────────┘
```

## Key Components

### HTTP Server (`internal/server/`)
- Chi router with middleware (auth, logging, rate limiting, metrics, tracing)
- Handlers for sessions, keys, MCP servers, tools, workspaces, blueprints, schedules, and SSE streams
- Swagger UI at `/api/docs` with embedded OpenAPI spec
- Prometheus `/metrics` and health endpoints (no auth required)
- SSE stream endpoint bypasses `otelhttp` and request timeout middleware (see Streaming below)

### Session Service (`internal/session/`)
- CRUD operations on session state stored in Redis hashes
- State machine with validated transitions (see Session Lifecycle below)
- FIFO session queue via `RPUSH`/`BLMOVE` with a processing list (reliable queue)
- Iteration tracking for multi-turn conversations
- PR service for commit/push/PR creation flow
- Review lifecycle methods (`StartReview`, `CompleteReview`)

### Worker Pool (`internal/worker/`)
- Configurable concurrency (N goroutines)
- Two queues: interactive (`queue:sessions`, API/UI work) and background (`queue:sessions:background`, cron schedules and webhook-triggered work). A worker takes from interactive first (`LMOVE` on both, then a 1 s `BLMOVE` on interactive), so a person never waits behind a nightly run
- Each worker moves the next session atomically into a single processing list and acks it after execution — sessions survive a crash between dequeue and completion
- Weighted capacity: a FIFO weighted semaphore with `workers.capacity` units (default = concurrency). A worker holds one unit while it waits for work; once it knows the session's weight (highest of session type, tools and MCP servers, default 1) it trades that unit for the full weight in one step, so two heavy sessions never deadlock and a heavy one is not starved by light ones
- Admission (opt-in): before dequeue a worker reads host pressure through a `HostReader` (`/proc/loadavg`, `/proc/meminfo`, cgroup v2 `cpu.max` / `memory.max` / `memory.current` / `memory.stat`). Over a threshold it leaves the queue alone and checks again after `check_interval_seconds`; unreadable files mean no pressure
- Startup recovery requeues sessions left in the processing list by the previous run (interrupted `running`/`cloning` reset to `pending`); a shutdown mid-execution requeues the session instead of failing it
- Per-session cancellable contexts for cancel support — user cancels end as `canceled`, the CLI gets SIGTERM (SIGKILL after 15 s, whole process group)
- Clone retries with backoff for transient git failures
- Transient provider failures (opt-in, `sessions.transient_retry`): the runner's `FailureClassifier` reads the CLI's final error (Claude Code: `result` event `is_error` / `api_error_status` / `api_error_type`, assistant `error`, a rejected `rate_limit_event`, usage-limit text). A rate limit, overload or usage limit sets the session back to `pending` with `retry_*` fields, parks it in `<queue>:delayed` (sorted set scored by due time) and pauses its AI key (`keypause:{provider:hash}`). A pool goroutine moves due entries back to their queue every second (Lua, atomic). The retry resumes the failed run's conversation (`claude --resume`) in the existing workspace. Startup recovery leaves parked sessions to the promoter. Retries produce no failure notification, callback or schedule outcome
- Stuck sweeper fails sessions stuck in `running`/`cloning` far past the maximum timeout (lost worker)
- Executor orchestrates: clone -> run CLI -> diff -> report

### Schedules (`internal/schedule/`)
- Recurring session templates stored in SQLite (`schedules` table) with a cron expression
- Scheduler goroutine checks every minute and fires due schedules via the session service (one catch-up run for missed backlog)
- Operator-only CRUD + run-now at `/api/v1/schedules`

### CLI Runner (`internal/tool/runner/`)
- `Runner` interface for pluggable AI tools
- **Claude Code** runner: `--output-format stream-json` parsing, supports MaxTurns and MaxBudgetUSD
- **Codex** runner: JSONL stream parsing (`--json --sandbox danger-full-access`), `CODEX_API_KEY` env var. Uses `danger-full-access` sandbox because Codex's Landlock sandbox does not work inside Docker (missing kernel support / capabilities). The Docker container itself provides isolation.
- Registry maps CLI names to Runner implementations
- Selected per-session via `config.cli` field (default: `claude-code`)
- Result extraction: prefers the `type: "result"` event text; falls back to the last `type: "assistant"` message text

### Stream Normalization (`internal/tool/runner/`)
- Converts CLI-specific events into a common stream format
- Normalized event types: `thinking`, `text`, `tool_use`, `tool_result`, `result`, `error`, `system`
- Both Claude Code and Codex output gets normalized before being sent to SSE clients
- FE consumers only need to handle normalized event types
- **Claude Code** normalizer: maps `assistant` blocks (thinking/text), `tool_use`/`tool_result`, `result`
- **Codex** normalizer: maps `item.completed` events — `agent_message` → `text`, `function_call` → `tool_use`, `function_call_output` → `tool_result`, `command_execution` → `tool_result`, `turn.completed` → `result`

### Streaming

**Worker side (`internal/worker/stream.go`):**
- Events published to Redis Pub/Sub channels (`session:{id}:stream`)
- Dual-write to history list (`session:{id}:history`) for reconnection
- Event types: system, git, cli, stream, result
- Done signal on separate channel (`session:{id}:done`)

**SSE handler (`internal/server/handlers/stream.go`):**
- `GET /api/v1/sessions/{id}/stream` opens a long-lived SSE connection
- Subscribes to Redis Pub/Sub *before* reading history to avoid missed events
- Replays full history, then streams live events
- Named events: `connected`, `done`, `timeout`; keepalive comments every 15s
- For terminal sessions (completed/failed/canceled/pr_created): replays history + sends `done` immediately
- Uses `http.ResponseController` for per-write deadlines (30s) instead of global `WriteTimeout`
- Auto-closes after 10 minutes

**Middleware considerations for SSE:**
- The SSE endpoint is excluded from the `chimw.Timeout` middleware group (long-lived connection)
- `otelhttp` wraps `http.ResponseWriter` without `http.Flusher` support — SSE requests bypass `otelhttp` via path-suffix check in `server.go`
- The PrometheusMetrics middleware's `responseWriter` implements `Flush()` (delegates to underlying writer) and `Unwrap()` (for `http.ResponseController` compatibility)
- Global `http.Server.WriteTimeout` is set to `0` (disabled) — SSE handler manages its own deadlines

### Session Type System (`internal/prompt/`)
- Five session types: `code` (default), `plan`, `review`, `pr_review`, `knowledge` — each with different behavior
- **code**: no template wrapping, user prompt passed directly to CLI (prompt required)
- **plan**: wraps user prompt in `plan.md` template — instructs AI to analyze repo and create implementation plan without modifying files (prompt required)
- **review**: wraps user prompt in `review.md` template — instructs AI to review code quality with structured JSON output, read-only (prompt optional — extra focus)
- **pr_review**: wraps user prompt in `pr_review.md` template — instructs AI to review a specific PR/MR diff via `git diff origin/{base}...HEAD`, outputs structured JSON (prompt optional — extra focus)
- **knowledge**: analyzes repo, then creates/updates `.codeforge/OVERVIEW.md`, `ARCHITECTURE.md`, `CONVENTIONS.md` — writes only inside `.codeforge/` (prompt optional — focus area)
- `review` and `pr_review` share one JSON output contract (`templates/review_schema.md`)
- Templates rendered via Go `text/template` with `embed.FS`
- Template rendering happens in the executor (`buildPrompt()`) at runtime, NOT at session creation time
- `Session.Prompt` always stores the original user prompt (displayed in FE), template is applied only when running the CLI
- `GET /api/v1/session-types` endpoint returns available types for FE toggle buttons

### Review System (`internal/review/`)
- **User-triggered action**, NOT an automatic step — user calls `POST /sessions/:id/review`
- **Async via worker pool**: `POST /review` returns 202, review enqueued to Redis FIFO queue, executed by worker (same path as instruct)
- Executor's `executeReview()` handles: resolve workspace → build `code_review` prompt → run CLI → parse output → store `ReviewResult`
- Multi-strategy parser: direct JSON, markdown code block, heuristic brace matching, fallback
- Review result stored on `Session.ReviewResult` field in Redis
- Full SSE streaming during review (events: `review_started`, CLI output, `review_completed`)
- Cancel support, worker pool concurrency control, configurable timeout — no HTTP timeout dependency
- Supports different CLI for review (e.g. Codex reviews Claude Code's output)

### PR Review System
- `pr_review` is a session type, NOT a separate system — reuses the entire session lifecycle
- **API trigger**: `POST /api/v1/sessions` with `session_type: "pr_review"`, `config.pr_number`, source/target branches
- **Webhook trigger**: GitHub/GitLab webhooks auto-create `pr_review` sessions (endpoints outside Bearer auth, verified via webhook secrets)
- **Clone strategy**: clones target branch (non-shallow), fetches PR ref via `git fetch origin pull/{N}/head:pr-{N}`, checks out local branch — handles fork PRs automatically
- **Completion**: executor parses `ReviewResult` from CLI output, stores on session; if `output_mode: "post_comments"`, automatically posts to GitHub/GitLab
- **Comment posting**: `POST /sessions/:id/post-review` endpoint for manual posting; uses GitHub Pull Request Reviews API (line-level comments, max 20) or GitLab Discussions API (position-based comments)
- **Comment formatting**: `internal/review/format.go` — severity labels (CRITICAL, MAJOR, MINOR, SUGGESTION), markdown summary body
- **GitHub review posting**: `internal/tool/git/github_review.go` — verdict mapping (approve→APPROVE, request_changes→REQUEST_CHANGES)
- **GitLab review posting**: `internal/tool/git/gitlab_review.go` — MR version SHAs for position-based comments, fallback to summary-only

### Webhook Receivers (`internal/server/handlers/webhook_receiver.go`)
- **GitHub**: HMAC-SHA256 signature verification via `X-Hub-Signature-256`, handles `pull_request` events (opened, synchronize, reopened) + `issue_comment` for `/review`, `/fix-cr`, `/fix` commands
- **GitLab**: constant-time `X-Gitlab-Token` comparison, handles `Merge Request Hook` events (open, update, reopen) + `Note Hook` for the same commands (system notes ignored)
- Draft PR/MR filtering: skipped unless `code_review.review_drafts` is true
- Configuration: `code_review.webhook_secrets.github`, `code_review.webhook_secrets.gitlab`, `code_review.default_key_name`, `code_review.default_cli`
- Routes registered outside Bearer auth group: `POST /api/v1/webhooks/github`, `POST /api/v1/webhooks/gitlab`

### Tool System (`internal/tools/`)
- High-level abstraction over MCP servers — users request tools by name, system handles MCP wiring
- **Registry** — SQLite-backed storage with scope (global / project-level)
- **Catalog** — 6 built-in tools: sentry (HTTP), jira, git, github, gitlab, playwright (stdio)
- **Resolver** — lookup chain: project scope -> global scope -> built-in catalog
- **Bridge** — converts resolved tools to MCP server configs for `.mcp.json` generation
- **Validator** — checks required config fields before session execution
- Per-session tool requests via `session.Config.Tools` field

### Blueprint System (`internal/blueprint/`)
- A blueprint is a named, reusable session request template with optional input parameters — a preset is a blueprint without parameters, a workflow is a blueprint with parameters
- Stored in SQLite (`blueprints` table, migration `007_blueprints.sql`); built-ins (`sentry-fixer`, `knowledge-update`, `repo-review`) seeded and kept current on startup
- **Running a blueprint is synchronous**: merge params with declared defaults (missing required → error), render every **string leaf** of the request JSON via Go `text/template` (`{{.Params.x}}`) — never the whole blob as one template, so param values with quotes/newlines cannot break the JSON — resolve the optional `tool_key_ref` into tool `auth_token` configs via the key registry, then submit the result through the normal create-session path
- **No separate runtime**: no workflow queue, run entities, per-step state, or workflow streams — the created session is a regular session with the ordinary lifecycle and SSE stream
- Operator-only CRUD + run at `/api/v1/blueprints` (ID-or-name lookup); `/api/v1/presets` is a deprecated alias over the same store
- Legacy `session_presets` / `workflow_definitions` / `workflow_configs` data auto-migrates into blueprints on startup (idempotent; configs become blueprints whose parameter defaults are the saved values); the legacy tables — including the dead `workflow_runs` / `workflow_run_steps` — remain dormant in the schema as a rollback archive

### SQLite (`internal/database/`)
- Embedded SQLite database for persistent storage of blueprints, schedules, keys, tools, and MCP server configs
- Auto-migration on startup; dormant legacy workflow/preset tables kept in the schema (data migrated into blueprints, retained for rollback)
- Default path: `/data/codeforge.db` (configurable via `CODEFORGE_SQLITE__PATH`)

### Git Integration (`internal/tool/git/`)
- Clone with `GIT_ASKPASS` for token auth (never in URL or .git/config)
- Provider detection from URL (GitHub, GitLab, custom domains)
- PR creation via GitHub/GitLab APIs
- Branch management, diff calculation

### MCP Server Registry (`internal/tool/mcp/`)
- Global and per-project MCP server registration
- Generates `.mcp.json` consumed by Claude Code at runtime
- Server configs stored in SQLite

### Security (`internal/crypto/`, `internal/keys/`)
- AES-256-GCM encryption for sensitive fields in Redis
- Key registry with 3-tier resolution: inline token -> registry lookup -> env var
- HMAC-SHA256 webhook signatures
- Path traversal guards on workspace deletion

## Redis Schema

All keys use configurable prefix (default: `codeforge:`).

| Key Pattern | Type | Description |
|-------------|------|-------------|
| `session:{id}:state` | Hash | Session state (all fields) |
| `session:{id}:stream` | Pub/Sub | Live event stream |
| `session:{id}:history` | List | Event history for reconnection |
| `session:{id}:done` | Pub/Sub | Completion signal |
| `session:{id}:iterations` | List | Iteration records (JSON) |
| `session:{id}:result` | String | Raw session result |
| `sessions:index` | Set | Index of all session IDs |
| `queue:sessions` | List | Interactive session queue (RPUSH/LMOVE/BLMOVE) |
| `queue:sessions:background` | List | Background session queue (schedules, webhooks) |
| `queue:sessions:processing` | List | Sessions being worked on — recovered/requeued on startup |
| `queue:sessions:delayed`, `queue:sessions:background:delayed` | Sorted Set | Sessions waiting for a transient-failure retry, score = due time (ms) |
| `keypause:{provider}:{key_hash}` | String | AI key held back until the stored time (ms), expires with it |
| `key:{name}` | Hash | Encrypted access key |
| `keys:index` | Set | Index of all key names |
| `mcp:global:{name}` | Hash | Global MCP server config |
| `mcp:global:index` | Set | Index of global MCP servers |
| `mcp:project:{id}:{name}` | Hash | Per-project MCP server config |
| `mcp:project:{id}:index` | Set | Per-project MCP server index |
| `workspace:{id}` | Hash | Workspace metadata |
| `workspaces:index` | Set | Index of all workspaces |
| `webhook:dedup:{repo}:{pr}:{sha}` | String | Webhook dedup (SETNX + TTL) |
| `ratelimit:{token_hash}` | Sorted Set | Sliding window rate limit |
| `input:sessions` | List | Redis-based session input channel |

## Session Lifecycle

```
pending ──▶ cloning ──▶ running ──▶ completed ──▶ creating_pr ──▶ pr_created
   │           │           │           │  ▲                           │
   │           │           │           │  │                           │
   │           │           │           ▼  │                           │
   │           │           │       reviewing                         │
   │           │           │                                         │
   │           │           │      awaiting_instruction ◀─────────────┘
   │           │           │           │  ▲
   │           │           │           │  │
   │           │           │           ▼  │
   │           │           │        running (iteration N)
   │           │           │
   ▼           ▼           ▼
 failed      failed      failed
```

### Session Lifecycle Flow

1. **Create**  → POST /sessions → pending → queue (RPUSH)
2. **Execute** → worker BLPOP → cloning → running → completed
3. **Review**  → POST /sessions/:id/review → 202 → reviewing → queue → worker → completed (with ReviewResult)
4. **Instruct** → POST /sessions/:id/instruct → awaiting_instruction → queue → worker → completed
5. **Create PR** → POST /sessions/:id/create-pr → creating_pr → pr_created
6. **Cancel**  → POST /sessions/:id/cancel → context cancel → failed

Steps 3-5 are repeatable. All queue operations go through Redis FIFO (RPUSH + BLPOP).
Review and instruct share the same worker pool — no separate execution path.

### States

- **pending**: Session created, queued for processing. Also the state of a session waiting for a transient-failure retry (`running → pending`); the API then shows `waiting_for_quota`
- **cloning**: Git repository being cloned
- **running**: AI CLI executing the prompt
- **completed**: CLI finished, results available — user can now review, instruct, or create PR
- **reviewing**: Code review in progress (enqueued via `POST /sessions/:id/review`, runs in worker pool)
- **failed**: Terminal state (clone/run/timeout/cancel failure)
- **awaiting_instruction**: Waiting for follow-up prompt (after `POST /sessions/:id/instruct`)
- **creating_pr**: PR/MR being created
- **pr_created**: PR/MR created successfully

### Valid Transitions

| From | To |
|------|----|
| pending | cloning, running, failed |
| cloning | running, failed |
| running | completed, failed, pending (shutdown requeue, transient retry) |
| completed | awaiting_instruction, creating_pr, reviewing |
| reviewing | completed, failed |
| awaiting_instruction | running, reviewing, failed |
| creating_pr | pr_created, failed |
| pr_created | awaiting_instruction, reviewing, creating_pr, completed |

## Observability

### Prometheus Metrics
- `codeforge_tasks_total` (counter) - sessions by status
- `codeforge_tasks_duration_seconds` (histogram) - execution time
- `codeforge_tasks_in_progress` (gauge) - active sessions
- `codeforge_queue_depth` (gauge) - queue size
- `codeforge_workers_active/total` (gauge) - worker utilization
- `codeforge_http_requests_total` (counter) - HTTP requests
- `codeforge_http_request_duration_seconds` (histogram) - HTTP latency
- `codeforge_webhook_deliveries_total` (counter) - webhook outcomes
- `codeforge_review_parse_failures_total` (counter) - review output parse failures
- `codeforge_admission_deferred_total{reason}` (counter) - dequeues held back by host pressure (`load`, `memory`)
- `codeforge_capacity_in_use` / `codeforge_capacity_total` (gauge) - weighted capacity taken / budget
- `codeforge_transient_retries_total{reason}` (counter) - sessions requeued after `rate_limited`, `overloaded` or `usage_limit`

### OpenTelemetry Tracing
- Spans: `task.execute`, `task.clone`, `task.run`
- Trace ID propagated through session lifecycle and webhook headers
- Configurable sampling rate, OTLP HTTP export
- HTTP instrumentation via `otelhttp`

## Directory Structure

```
cmd/codeforge/          # Application entrypoint
internal/
  apperror/             # Application error types
  blueprint/            # Blueprints: session request templates + builtins + legacy migration
  config/               # Configuration loading (koanf)
  crypto/               # AES-256-GCM encryption
  database/             # SQLite wrapper + migrations
  keys/                 # Access key registry + resolver
  logger/               # Structured logging (slog)
  metrics/              # Prometheus metric definitions
  prompt/               # Prompt templates (embed FS, session types: code, plan, review, pr_review)
  redisclient/          # Redis client wrapper
  review/               # Code review types, output parser, comment formatting
  server/               # HTTP server + handlers + middleware
    handlers/           # Request handlers (sessions, webhook receiver, stream, etc.)
  session/              # Session model, service, state machine
  schedule/             # Recurring (cron) sessions — store + scheduler
  tool/                 # Tool subsystem namespace (low-level)
    git/                # Git operations (clone, branch, PR, review posting)
    runner/             # CLI runner interface + implementations (Claude, Codex)
    mcp/                # MCP server registry + installer
  tools/                # Tool system (high-level: catalog, registry, resolver, bridge)
  tracing/              # OpenTelemetry setup
  webhook/              # Webhook sender with HMAC + retries
  worker/               # Worker pool, executor, streamer, normalizer
  workspace/            # Workspace manager + cleanup
api/                    # OpenAPI specification
deployments/            # Docker, docker-compose files
tests/                  # Integration tests, mock CLI
```
