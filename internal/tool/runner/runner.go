package runner

import (
	"context"
	"encoding/json"
	"time"
)

// Runner is the interface for CLI tool execution.
type Runner interface {
	Run(ctx context.Context, opts RunOptions) (*RunResult, error)
}

// RunOptions configures a CLI run.
type RunOptions struct {
	Prompt             string
	WorkDir            string
	Model              string
	APIKey             string
	MaxTurns           int
	MaxBudgetUSD       float64
	MCPConfigPath      string // path to .mcp.json (Claude Code --mcp-config)
	AppendSystemPrompt string // extra context appended to system prompt (Claude Code --append-system-prompt)
	AllowedTools       string // comma-separated tool allowlist (Claude Code --allowedTools)
	ResumeSessionID    string // CLI-native conversation id to resume (Claude Code --resume)
	OnEvent            func(event json.RawMessage)
}

// RunResult holds the output of a CLI run.
type RunResult struct {
	Output                   string
	ExitCode                 int
	Duration                 time.Duration
	InputTokens              int
	OutputTokens             int
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	CostUSD                  float64
	NumTurns                 int
	CLISessionID             string            // CLI-native conversation id (Claude Code session_id), empty for CLIs without one
	Transient                *TransientFailure // set when the run failed on a provider rate limit, overload or usage limit
}

// RunnerMeta holds CLI-specific metadata used by the executor to select
// the correct normalizer and AI provider without hardcoded switch statements.
type RunnerMeta struct {
	NormalizerFactory func() StreamNormalizer
	AIProvider        string // "anthropic", "openai", "cursor"
}
