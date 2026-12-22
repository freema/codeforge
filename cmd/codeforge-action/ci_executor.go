package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/freema/codeforge/internal/prompt"
	"github.com/freema/codeforge/internal/review"
	"github.com/freema/codeforge/internal/tool/git"
	"github.com/freema/codeforge/internal/tool/runner"
)

// defaultBranch is the fallback base branch when none is detected from CI context.
const defaultBranch = "main"

// CIExecutor runs a single CI session — no Redis, no queue, no HTTP server.
type CIExecutor struct {
	cfg Config
	// postReview posts a parsed review to the PR/MR. A field so tests can
	// observe whether a review would have been published.
	postReview func(ctx context.Context, ciCtx *CIContext, reviewResult *review.ReviewResult) (string, error)
}

// NewCIExecutor creates a CI executor with the given configuration.
func NewCIExecutor(cfg Config) *CIExecutor {
	e := &CIExecutor{cfg: cfg}
	e.postReview = e.postReviewComments
	return e
}

// Execute runs the CI session and returns an exit code (0 = success, 1 = failure/request_changes).
func (e *CIExecutor) Execute(ctx context.Context) int {
	ciCtx, err := DetectCIContext()
	if err != nil {
		slog.Error("failed to detect CI context", "error", err)
		return 1
	}

	slog.Info("CI context detected",
		"platform", ciCtx.Platform,
		"repo", ciCtx.RepoURL,
		"pr_number", ciCtx.PRNumber,
		"base_branch", ciCtx.BaseBranch,
		"head_sha", ciCtx.HeadSHA,
		"work_dir", ciCtx.WorkDir,
	)

	// Fail fast on tokens that cannot perform the requested operations,
	// before spending minutes on AI execution.
	if err := validateProviderToken(e.cfg, ciCtx); err != nil {
		slog.Error("provider token cannot perform requested operations", "error", err)
		return 1
	}

	// Ensure CLI is available
	if err := e.ensureCLI(ctx); err != nil {
		slog.Error("failed to install CLI", "cli", e.cfg.CLI, "error", err)
		return 1
	}

	// Write MCP config if provided
	mcpConfigPath, err := e.writeMCPConfig(ciCtx.WorkDir)
	if err != nil {
		slog.Error("failed to write MCP config", "error", err)
		return 1
	}

	// Build prompt
	taskPrompt, err := e.buildPrompt(ciCtx)
	if err != nil {
		slog.Error("failed to build prompt", "error", err)
		return 1
	}

	// Build system context from .codeforge/ and CLAUDE.md
	systemContext := e.buildSystemContext(ciCtx.WorkDir)

	// Create runner
	cliRunner := e.createRunner()

	slog.Info("running CLI",
		"cli", e.cfg.CLI,
		"model", e.cfg.Model,
		"session_type", e.cfg.SessionType,
		"has_system_context", systemContext != "",
	)

	startTime := time.Now()

	// Run CLI
	result, err := cliRunner.Run(ctx, runner.RunOptions{
		Prompt:             taskPrompt,
		WorkDir:            ciCtx.WorkDir,
		Model:              e.cfg.Model,
		APIKey:             e.cfg.APIKey,
		MaxTurns:           e.cfg.MaxTurns,
		MCPConfigPath:      mcpConfigPath,
		AppendSystemPrompt: systemContext,
		AllowedTools:       e.cfg.AllowedTools,
		OnEvent: func(event json.RawMessage) {
			// Log only event type for progress visibility, not full payload.
			// Writing full events to stderr causes deadlock when pipe buffer fills.
			var ev struct {
				Type    string `json:"type"`
				Subtype string `json:"subtype,omitempty"`
			}
			if json.Unmarshal(event, &ev) == nil && ev.Type != "" {
				if ev.Subtype != "" {
					slog.Info("stream event", "type", ev.Type, "subtype", ev.Subtype)
				}
			}
		},
	})

	return e.finishRun(ctx, ciCtx, result, err, time.Since(startTime))
}

// finishRun turns the CLI run outcome into the action's exit code.
func (e *CIExecutor) finishRun(ctx context.Context, ciCtx *CIContext, result *runner.RunResult, runErr error, duration time.Duration) int {
	// The runner returns a result together with the error when the CLI exits
	// non-zero. Whatever text it printed is an error message, not a result:
	// fail the job and publish nothing.
	if runErr != nil {
		attrs := []any{"error", runErr, "duration", duration}
		if result != nil {
			attrs = append(attrs, "exit_code", result.ExitCode)
			if result.Output != "" {
				attrs = append(attrs, "output", truncateForLog(result.Output))
			}
		}
		slog.Error("CLI execution failed", attrs...)
		return 1
	}
	if result == nil {
		slog.Error("CLI returned no result", "duration", duration)
		return 1
	}

	slog.Info("CLI completed",
		"exit_code", result.ExitCode,
		"duration", duration,
		"input_tokens", result.InputTokens,
		"output_tokens", result.OutputTokens,
		"output_length", len(result.Output),
	)

	// Log raw output for debugging when it's short enough
	if len(result.Output) > 0 && len(result.Output) < 2000 {
		slog.Info("CLI raw output", "output", result.Output)
	} else if len(result.Output) == 0 {
		slog.Warn("CLI returned empty output")
	}

	// Handle result based on session type
	return e.handleResult(ctx, ciCtx, result, duration)
}

// ensureCLI checks if the CLI binary is available, installs it if needed.
func (e *CIExecutor) ensureCLI(ctx context.Context) error {
	var binaryName string
	switch e.cfg.CLI {
	case cliClaudeCode:
		binaryName = "claude"
	case cliCodex:
		binaryName = "codex"
	default:
		return fmt.Errorf("unknown CLI: %s", e.cfg.CLI)
	}

	// Check if already available
	if _, err := exec.LookPath(binaryName); err == nil {
		slog.Info("CLI already available", "cli", e.cfg.CLI)
		return nil
	}

	slog.Info("installing CLI", "cli", e.cfg.CLI)

	var pkg string
	switch e.cfg.CLI {
	case cliClaudeCode:
		pkg = "@anthropic-ai/claude-code"
	case cliCodex:
		pkg = "@openai/codex"
	}

	cmd := exec.CommandContext(ctx, "npm", "install", "-g", pkg)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("npm install %s: %w", pkg, err)
	}

	// Verify installation
	if _, err := exec.LookPath(binaryName); err != nil {
		return fmt.Errorf("CLI %q not found after installation", binaryName)
	}

	slog.Info("CLI installed successfully", "cli", e.cfg.CLI)
	return nil
}

// writeMCPConfig writes the MCP configuration to .mcp.json if provided.
func (e *CIExecutor) writeMCPConfig(workDir string) (string, error) {
	if e.cfg.MCPConfig == "" {
		return "", nil
	}

	mcpPath := filepath.Join(workDir, ".mcp.json")

	// If it's a path to an existing file, use it directly
	if _, err := os.Stat(e.cfg.MCPConfig); err == nil {
		return e.cfg.MCPConfig, nil
	}

	// Otherwise treat as JSON string
	if err := os.WriteFile(mcpPath, []byte(e.cfg.MCPConfig), 0644); err != nil {
		return "", fmt.Errorf("writing .mcp.json: %w", err)
	}

	return mcpPath, nil
}

// buildPrompt constructs the prompt based on session type and CI context.
func (e *CIExecutor) buildPrompt(ciCtx *CIContext) (string, error) {
	switch e.cfg.SessionType {
	case "pr_review":
		return e.buildPRReviewPrompt(ciCtx)
	case "code_review":
		return e.buildCodeReviewPrompt(ciCtx)
	case "knowledge_update":
		return e.buildKnowledgeUpdatePrompt()
	case "custom":
		return e.cfg.Prompt, nil
	default:
		return "", fmt.Errorf("unknown session type: %s", e.cfg.SessionType)
	}
}

func (e *CIExecutor) buildPRReviewPrompt(ciCtx *CIContext) (string, error) {
	userPrompt := e.cfg.Prompt
	prNumber := ciCtx.PRNumber
	prBranch := ciCtx.PRBranch
	baseBranch := ciCtx.BaseBranch

	if baseBranch == "" {
		baseBranch = defaultBranch
	}

	return prompt.RenderPRReviewPrompt(prompt.PRReviewData{
		UserPrompt: userPrompt,
		PRNumber:   prNumber,
		PRBranch:   prBranch,
		BaseBranch: baseBranch,
	})
}

func (e *CIExecutor) buildCodeReviewPrompt(ciCtx *CIContext) (string, error) {
	baseBranch := ciCtx.BaseBranch
	if baseBranch == "" {
		baseBranch = defaultBranch
	}

	userPrompt := e.cfg.Prompt
	if userPrompt == "" {
		userPrompt = "Review the changes on this branch compared to " + baseBranch
	}

	return prompt.Render("code_review", prompt.CodeReviewData{
		OriginalPrompt: userPrompt,
	})
}

func (e *CIExecutor) buildKnowledgeUpdatePrompt() (string, error) {
	// The knowledge template combines analyze + update in one prompt.
	// The configured prompt is an optional focus area — empty is fine.
	return prompt.RenderTaskPrompt("knowledge", e.cfg.Prompt)
}

// buildSystemContext reads .codeforge/ knowledge files and CLAUDE.md to build system context.
func (e *CIExecutor) buildSystemContext(workDir string) string {
	var ctx strings.Builder

	// Read .codeforge/ knowledge files
	for _, f := range []string{"OVERVIEW.md", "ARCHITECTURE.md", "CONVENTIONS.md"} {
		path := filepath.Join(workDir, ".codeforge", f)
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			ctx.WriteString("# " + strings.TrimSuffix(f, ".md") + "\n\n")
			ctx.WriteString(string(data))
			ctx.WriteString("\n\n")
		}
	}

	// Read CLAUDE.md (project instructions)
	claudeMD := filepath.Join(workDir, "CLAUDE.md")
	if data, err := os.ReadFile(claudeMD); err == nil && len(data) > 0 {
		ctx.WriteString("# Project Instructions\n\n")
		ctx.WriteString(string(data))
		ctx.WriteString("\n\n")
	}

	return ctx.String()
}

// createRunner creates the appropriate CLI runner.
func (e *CIExecutor) createRunner() runner.Runner {
	switch e.cfg.CLI {
	case cliCodex:
		return runner.NewCodexRunner("codex")
	default:
		return runner.NewClaudeRunner("claude")
	}
}

// truncateForLog keeps log lines bounded.
func truncateForLog(s string) string {
	const limit = 2000
	if len(s) > limit {
		return s[:limit] + "... (truncated)"
	}
	return s
}

// handleResult processes the CLI output based on session type.
func (e *CIExecutor) handleResult(ctx context.Context, ciCtx *CIContext, result *runner.RunResult, duration time.Duration) int {
	switch e.cfg.SessionType {
	case "pr_review", "code_review":
		return e.handleReviewResult(ctx, ciCtx, result, duration)
	case "knowledge_update":
		return e.handleKnowledgeResult(ctx, ciCtx, result)
	case "custom":
		return e.handleCustomResult(ciCtx, result)
	default:
		fmt.Println(result.Output)
		return 0
	}
}

func (e *CIExecutor) handleReviewResult(ctx context.Context, ciCtx *CIContext, result *runner.RunResult, duration time.Duration) int {
	// Only a structured review is published. Free text (an error message, a
	// refusal, a truncated answer) must not end up on the PR as a review or
	// let the job pass as if a review had happened.
	reviewResult, ok := review.ParseStructured(result.Output)
	if !ok {
		slog.Error("CLI output is not a structured review; nothing was posted",
			"output", truncateForLog(result.Output))
		e.writeOutput(ciCtx, nil, result.Output, result.InputTokens, result.OutputTokens, "")
		return 1
	}

	reviewResult.DurationSeconds = duration.Seconds()
	reviewResult.ReviewedBy = e.cfg.CLI + ":" + e.cfg.Model

	// Post comments first (if enabled and we have a PR) so the review URL
	// can be included in the CI outputs.
	var reviewURL string
	if e.cfg.PostComments && ciCtx.PRNumber > 0 && e.cfg.ProviderToken != "" {
		url, err := e.postReview(ctx, ciCtx, reviewResult)
		if err != nil {
			slog.Error("failed to post review comments", "error", err)
			// Don't fail the action for comment posting failures
		} else {
			reviewURL = url
		}
	}

	// Write output based on format
	e.writeOutput(ciCtx, reviewResult, result.Output, result.InputTokens, result.OutputTokens, reviewURL)

	// Exit code based on verdict (only fail if explicitly configured)
	if e.cfg.FailOnRequestChanges && reviewResult.Verdict == review.VerdictRequestChanges {
		return 1
	}
	return 0
}

func (e *CIExecutor) handleKnowledgeResult(_ context.Context, ciCtx *CIContext, result *runner.RunResult) int {
	slog.Info("knowledge update completed", "output_length", len(result.Output))

	// Write output
	e.writeOutput(ciCtx, nil, result.Output, result.InputTokens, result.OutputTokens, "")

	if result.ExitCode != 0 {
		return 1
	}
	return 0
}

func (e *CIExecutor) handleCustomResult(ciCtx *CIContext, result *runner.RunResult) int {
	e.writeOutput(ciCtx, nil, result.Output, result.InputTokens, result.OutputTokens, "")

	if result.ExitCode != 0 {
		return 1
	}
	return 0
}

// writeOutput writes results to the appropriate CI output mechanism.
func (e *CIExecutor) writeOutput(ciCtx *CIContext, reviewResult *review.ReviewResult, rawOutput string, inputTokens, outputTokens int, reviewURL string) {
	switch ciCtx.Platform {
	case PlatformGitHub:
		writeGitHubOutput(ciCtx, reviewResult, rawOutput, e.cfg.OutputFormat, inputTokens, outputTokens, reviewURL)
	case PlatformGitLab:
		writeGitLabOutput(reviewResult, rawOutput, e.cfg.OutputFormat, inputTokens, outputTokens, reviewURL)
	default:
		// Fallback: write to stdout
		if reviewResult != nil && e.cfg.OutputFormat == "json" {
			data, _ := json.MarshalIndent(reviewResult, "", "  ")
			fmt.Println(string(data))
		} else {
			fmt.Println(rawOutput)
		}
	}
}

// postReviewComments posts review results as PR/MR comments and returns the
// review URL when the provider reports one.
func (e *CIExecutor) postReviewComments(ctx context.Context, ciCtx *CIContext, reviewResult *review.ReviewResult) (string, error) {
	repoURL := ciCtx.RepoURL
	if repoURL == "" {
		return "", fmt.Errorf("repo URL not available")
	}

	// Provider domains from CI env (CI_SERVER_URL & co.) so self-managed
	// instances resolve to the right provider. The action has no key
	// registry — env is the only domain source here.
	repoInfo, err := git.ParseRepoURL(repoURL, envProviderDomains())
	if err != nil {
		return "", fmt.Errorf("parsing repo URL: %w", err)
	}

	postResult, err := git.PostReviewComments(
		ctx,
		repoInfo,
		e.cfg.ProviderToken,
		ciCtx.PRNumber,
		reviewResult,
		review.FormatSummaryBody,
		review.FormatIssueComment,
	)
	if err != nil {
		return "", err
	}

	slog.Info("review comments posted",
		"review_url", postResult.ReviewURL,
		"comments_posted", postResult.CommentsPosted,
	)
	return postResult.ReviewURL, nil
}

// validateProviderToken fails fast when the resolved provider token cannot
// perform the operations the run will attempt. GitLab CI job tokens
// (CI_JOB_TOKEN) are not accepted as PRIVATE-TOKEN by the MR discussions
// API — posting would fail with silent 401s after minutes of AI execution.
func validateProviderToken(cfg Config, ciCtx *CIContext) error {
	if !cfg.PostComments || ciCtx.PRNumber == 0 || ciCtx.Platform != PlatformGitLab {
		return nil
	}
	if cfg.SessionType != "pr_review" && cfg.SessionType != "code_review" {
		return nil
	}
	if cfg.ProviderTokenSource == tokenSourceCIJobToken {
		return fmt.Errorf("GitLab CI job tokens cannot post MR discussions; set GITLAB_TOKEN to a project access token with api scope, or set post_comments=false (CI_JOB_TOKEN works for cloning only)")
	}
	return nil
}
