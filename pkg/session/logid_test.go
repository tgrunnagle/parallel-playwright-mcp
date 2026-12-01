package session

import "testing"

func TestLogID(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"session ID", "sess-1a2b3c4d-5e6f-7a8b-9c0d-112233445566", "sess-1a2b3c4d"},
		{"short session ID", "sess-1a2b", "sess-1a2b"},
		{"prefix only", "sess-", "sess-"},
		{"no prefix", "invalid-session-0000", "invalid-"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LogID(tt.id); got != tt.want {
				t.Errorf("LogID(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}
