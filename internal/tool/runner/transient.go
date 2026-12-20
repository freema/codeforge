package runner

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FailureClass names a provider-side failure the CLI gave up on.
type FailureClass string

const (
	FailureRateLimited FailureClass = "rate_limited"
	FailureOverloaded  FailureClass = "overloaded"
	FailureUsageLimit  FailureClass = "usage_limit"
)

// TransientFailure is a run that failed only because the provider refused
// the work for now; the same run is expected to succeed later. RetryAt is
// set when the CLI reported when the limit resets.
type TransientFailure struct {
	Class   FailureClass
	RetryAt time.Time
	Message string
}

// FailureClassifier watches one run's output stream and decides whether the
// run's final error is transient. Each CLI brings its own; a CLI without one
// never reports transient failures.
type FailureClassifier interface {
	Observe(line []byte)
	Classify(failed bool, stderr string) *TransientFailure
}

// claudeFailureClassifier reads Claude Code stream-json: the final result
// event (is_error, result text, api_error_status, api_error_type), assistant
// messages carrying an API error, and rate_limit_event.
type claudeFailureClassifier struct {
	isError        bool
	resultText     string
	apiErrorStatus int
	apiErrorType   string
	assistantError string
	assistantText  string
	limitRejected  bool
	limitResetsAt  int64
}

func newClaudeFailureClassifier() *claudeFailureClassifier {
	return &claudeFailureClassifier{}
}

func (c *claudeFailureClassifier) Observe(line []byte) {
	var ev struct {
		Type           string          `json:"type"`
		IsError        bool            `json:"is_error"`
		Result         string          `json:"result"`
		APIErrorStatus json.RawMessage `json:"api_error_status"`
		APIErrorType   string          `json:"api_error_type"`
		Error          json.RawMessage `json:"error"`
		Message        struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
		RateLimitInfo struct {
			Status   string  `json:"status"`
			ResetsAt float64 `json:"resetsAt"`
		} `json:"rate_limit_info"`
	}
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}

	switch ev.Type {
	case "result":
		c.isError = ev.IsError
		c.resultText = ev.Result
		c.apiErrorStatus = rawInt(ev.APIErrorStatus)
		c.apiErrorType = ev.APIErrorType
	case "assistant":
		var errStr string
		if json.Unmarshal(ev.Error, &errStr) == nil && errStr != "" {
			c.assistantError = errStr
			var sb strings.Builder
			for _, b := range ev.Message.Content {
				if b.Type == "text" {
					sb.WriteString(b.Text)
				}
			}
			c.assistantText = sb.String()
		}
	case "rate_limit_event":
		if ev.RateLimitInfo.Status == "rejected" {
			c.limitRejected = true
			c.limitResetsAt = int64(ev.RateLimitInfo.ResetsAt)
		}
	}
}

func rawInt(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		n, _ = strconv.Atoi(s)
	}
	return n
}

var (
	usageLimitText  = regexp.MustCompile(`(?i)usage limit reached|hit your (?:usage )?limit`)
	usageLimitReset = regexp.MustCompile(`limit reached\|(\d{9,})`)
	rateLimitText   = regexp.MustCompile(`(?i)rate_limit_error|API Error: 429\b|\b429 Too Many Requests`)
	overloadedText  = regexp.MustCompile(`(?i)overloaded_error|API Error: 529\b|\b529 Overloaded`)
)

func (c *claudeFailureClassifier) Classify(failed bool, stderr string) *TransientFailure {
	if !failed && !c.isError {
		return nil
	}

	text := strings.Join(nonEmpty(c.resultText, c.assistantText, stderr), "\n")
	message := firstLine(text)

	switch {
	case c.limitRejected || usageLimitText.MatchString(text):
		f := &TransientFailure{Class: FailureUsageLimit, Message: message}
		if c.limitResetsAt > 0 {
			f.RetryAt = time.Unix(c.limitResetsAt, 0).UTC()
		} else if m := usageLimitReset.FindStringSubmatch(text); m != nil {
			if ts, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				f.RetryAt = time.Unix(ts, 0).UTC()
			}
		}
		return f
	case c.apiErrorType == "rate_limit_error" || c.apiErrorStatus == 429 ||
		c.assistantError == "rate_limit" || rateLimitText.MatchString(text):
		return &TransientFailure{Class: FailureRateLimited, Message: message}
	case c.apiErrorType == "overloaded_error" || c.apiErrorStatus == 529 || overloadedText.MatchString(text):
		return &TransientFailure{Class: FailureOverloaded, Message: message}
	}
	return nil
}

func nonEmpty(parts ...string) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}
