package runner

import (
	"testing"
	"time"
)

func TestClaudeFailureClassifier(t *testing.T) {
	const initLine = `{"type":"system","subtype":"init","session_id":"s-1"}`

	tests := []struct {
		name        string
		lines       []string
		failed      bool
		stderr      string
		wantClass   FailureClass
		wantRetryAt time.Time
		wantNil     bool
	}{
		{
			name:    "successful run is never transient",
			lines:   []string{initLine, `{"type":"result","subtype":"success","is_error":false,"result":"Fixed the rate_limit_error handling."}`},
			wantNil: true,
		},
		{
			name: "rate limit error text in final result",
			lines: []string{initLine,
				`{"type":"result","subtype":"success","is_error":true,"result":"API Error: 429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Number of request tokens has exceeded your per-minute rate limit\"}}"}`},
			failed:    true,
			wantClass: FailureRateLimited,
		},
		{
			name: "overloaded error text in final result",
			lines: []string{initLine,
				`{"type":"result","subtype":"success","is_error":true,"result":"API Error: 529 {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}"}`},
			failed:    true,
			wantClass: FailureOverloaded,
		},
		{
			name:      "is_error result with exit code 0 still classified",
			lines:     []string{`{"type":"result","is_error":true,"result":"API Error: 529 Overloaded"}`},
			wantClass: FailureOverloaded,
		},
		{
			name:      "structured api_error_type wins over text",
			lines:     []string{`{"type":"result","is_error":true,"api_error_status":429,"api_error_type":"rate_limit_error","result":"Request rejected"}`},
			failed:    true,
			wantClass: FailureRateLimited,
		},
		{
			name:      "structured 529 status",
			lines:     []string{`{"type":"result","is_error":true,"api_error_status":529,"result":"Request failed"}`},
			failed:    true,
			wantClass: FailureOverloaded,
		},
		{
			name: "assistant api error message with rate_limit error field",
			lines: []string{initLine,
				`{"type":"assistant","error":"rate_limit","message":{"content":[{"type":"text","text":"API Error: Request rejected"}]}}`,
				`{"type":"result","is_error":true,"result":"API Error: Request rejected"}`},
			failed:    true,
			wantClass: FailureRateLimited,
		},
		{
			name:        "legacy usage limit text carries the reset time",
			lines:       []string{`{"type":"result","is_error":true,"result":"Claude AI usage limit reached|1766242800"}`},
			failed:      true,
			wantClass:   FailureUsageLimit,
			wantRetryAt: time.Unix(1766242800, 0).UTC(),
		},
		{
			name: "rejected rate_limit_event carries the reset time",
			lines: []string{initLine,
				`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1766246400,"rateLimitType":"five_hour"}}`,
				`{"type":"result","is_error":true,"result":"You've hit your limit · resets 5pm"}`},
			failed:      true,
			wantClass:   FailureUsageLimit,
			wantRetryAt: time.Unix(1766246400, 0).UTC(),
		},
		{
			name:      "usage limit text without reset time",
			lines:     []string{`{"type":"result","is_error":true,"result":"You've hit your usage limit"}`},
			failed:    true,
			wantClass: FailureUsageLimit,
		},
		{
			name: "allowed rate_limit_event alone is not a failure cause",
			lines: []string{
				`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":1766246400}}`,
				`{"type":"result","is_error":true,"result":"Error: tool crashed"}`},
			failed:  true,
			wantNil: true,
		},
		{
			name:      "overload reported only on stderr",
			failed:    true,
			stderr:    "API Error: 529 {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}",
			wantClass: FailureOverloaded,
		},
		{
			name:    "other errors are not transient",
			lines:   []string{`{"type":"result","is_error":true,"result":"Credit balance is too low"}`},
			failed:  true,
			wantNil: true,
		},
		{
			name:    "invalid request is not transient",
			lines:   []string{`{"type":"result","is_error":true,"api_error_status":400,"api_error_type":"invalid_request_error","result":"API Error: 400 prompt is too long"}`},
			failed:  true,
			wantNil: true,
		},
		{
			name:    "crash without output is not transient",
			failed:  true,
			stderr:  "node: segmentation fault",
			wantNil: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newClaudeFailureClassifier()
			for _, l := range tt.lines {
				c.Observe([]byte(l))
			}
			got := c.Classify(tt.failed, tt.stderr)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("Classify() = %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("Classify() = nil, want %s", tt.wantClass)
			}
			if got.Class != tt.wantClass {
				t.Errorf("Class = %s, want %s", got.Class, tt.wantClass)
			}
			if !got.RetryAt.Equal(tt.wantRetryAt) {
				t.Errorf("RetryAt = %v, want %v", got.RetryAt, tt.wantRetryAt)
			}
			if got.Message == "" {
				t.Error("Message is empty")
			}
		})
	}
}
