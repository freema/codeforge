package redisclient

import (
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"password only", "redis://:s3cret@redis:6379", "redis://redis:6379"},
		{"user and password", "rediss://app:s3cret@cache.internal:6380/2", "rediss://cache.internal:6380/2"},
		{"no credentials", "redis://localhost:6379", "redis://localhost:6379"},
		{"query is dropped", "redis://:s3cret@redis:6379/0?password=s3cret", "redis://redis:6379/0"},
		{"unparseable", "redis://:s3cret@[bad", "(unparseable redis url)"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RedactURL(tt.in)
			if got != tt.want {
				t.Errorf("RedactURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if strings.Contains(got, "s3cret") {
				t.Errorf("RedactURL(%q) leaked the password: %q", tt.in, got)
			}
		})
	}
}
