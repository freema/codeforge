package session

import "testing"

func TestQueueName(t *testing.T) {
	tests := []struct {
		priority Priority
		want     string
	}{
		{"", "queue:sessions"},
		{PriorityInteractive, "queue:sessions"},
		{PriorityBackground, "queue:sessions:background"},
		{Priority("unknown"), "queue:sessions"},
	}
	for _, tt := range tests {
		t.Run(string(tt.priority), func(t *testing.T) {
			if got := QueueName("queue:sessions", tt.priority); got != tt.want {
				t.Errorf("QueueName(%q) = %q, want %q", tt.priority, got, tt.want)
			}
		})
	}
}

func TestNormalizePriority(t *testing.T) {
	tests := []struct {
		in   Priority
		want Priority
	}{
		{"", PriorityInteractive},
		{PriorityInteractive, PriorityInteractive},
		{PriorityBackground, PriorityBackground},
		{Priority("urgent"), PriorityInteractive},
	}
	for _, tt := range tests {
		if got := normalizePriority(tt.in); got != tt.want {
			t.Errorf("normalizePriority(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
