package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freema/codeforge/internal/review"
	"github.com/freema/codeforge/internal/tool/runner"
)

// reviewExecutor returns an executor configured to post review comments, with
// posting replaced by a counter, plus the GITHUB_OUTPUT file it writes to.
func reviewExecutor(t *testing.T) (*CIExecutor, *CIContext, *int, string) {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "github_output")
	t.Setenv("GITHUB_OUTPUT", outPath)
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	e := NewCIExecutor(Config{
		SessionType:   "pr_review",
		CLI:           cliClaudeCode,
		PostComments:  true,
		ProviderToken: "token",
		OutputFormat:  "json",
	})
	posted := 0
	e.postReview = func(context.Context, *CIContext, *review.ReviewResult) (string, error) {
		posted++
		return "https://example.test/review/1", nil
	}
	return e, &CIContext{Platform: PlatformGitHub, PRNumber: 7}, &posted, outPath
}

func readOutput(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func TestFinishRun_CLIFailureFailsWithoutPosting(t *testing.T) {
	e, ciCtx, posted, outPath := reviewExecutor(t)

	// The runner returns both a result and an error when the CLI exits non-zero.
	result := &runner.RunResult{Output: "API Error: 401 authentication_error", ExitCode: 1}
	code := e.finishRun(context.Background(), ciCtx, result, errors.New("claude CLI exited with code 1"), time.Second)

	if code == 0 {
		t.Error("exit code = 0, want non-zero when the CLI failed")
	}
	if *posted != 0 {
		t.Errorf("review posted %d time(s), want 0 when the CLI failed", *posted)
	}
	if out := readOutput(t, outPath); strings.Contains(out, "verdict=") {
		t.Errorf("a verdict was written for a failed run:\n%s", out)
	}
}

func TestFinishRun_UnstructuredReviewOutputFailsWithoutPosting(t *testing.T) {
	e, ciCtx, posted, outPath := reviewExecutor(t)

	result := &runner.RunResult{Output: "Something went wrong, no review produced.", ExitCode: 0}
	code := e.finishRun(context.Background(), ciCtx, result, nil, time.Second)

	if code == 0 {
		t.Error("exit code = 0, want non-zero when the output is not a review")
	}
	if *posted != 0 {
		t.Errorf("review posted %d time(s), want 0 for unstructured output", *posted)
	}
	out := readOutput(t, outPath)
	if strings.Contains(out, "verdict=") {
		t.Errorf("a verdict was written for unstructured output:\n%s", out)
	}
	if !strings.Contains(out, "Something went wrong") {
		t.Errorf("raw output should stay available to later steps, got:\n%s", out)
	}
}

func TestFinishRun_StructuredReviewIsPosted(t *testing.T) {
	e, ciCtx, posted, outPath := reviewExecutor(t)

	result := &runner.RunResult{Output: `{"verdict":"approve","score":9,"summary":"ok","issues":[]}`, ExitCode: 0}
	code := e.finishRun(context.Background(), ciCtx, result, nil, time.Second)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if *posted != 1 {
		t.Errorf("review posted %d time(s), want 1", *posted)
	}
	if out := readOutput(t, outPath); !strings.Contains(out, "verdict=approve") {
		t.Errorf("verdict missing from output:\n%s", out)
	}
}
