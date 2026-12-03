// Package privacy provides log filtering for sensitive data.
package privacy

import (
	"testing"
)

func TestFilterLogRedactsIPs(t *testing.T) {
	input := `2026-11-25T10:30:00Z info user=alice ip=192.168.1.100 action=login success=true`
	expected := `2026-11-25T10:30:00Z info user=alice ip=[REDACTED] action=login success=true`

	result := FilterLog([]byte(input))
	if string(result) != expected {
		t.Errorf("FilterLog() = %q, want %q", result, expected)
	}
}

func TestFilterLogRedactsUUIDs(t *testing.T) {
	input := `2026-11-25T10:30:00Z info session-id=550e8400-e29b-41d4-a716-446655440000 action=view`
	expected := `2026-11-25T10:30:00Z info session-id=[REDACTED] action=view`

	result := FilterLog([]byte(input))
	if string(result) != expected {
		t.Errorf("FilterLog() = %q, want %q", result, expected)
	}
}

func TestFilterLogRedactsSHAHashes(t *testing.T) {
	input := `2026-11-25T10:30:00Z info sha256=a1b2c3d4e5f6789012345678901234567890123456789012345678901234abcd action=verify`
	expected := `2026-11-25T10:30:00Z info sha256=[REDACTED] action=verify`

	result := FilterLog([]byte(input))
	if string(result) != expected {
		t.Errorf("FilterLog() = %q, want %q", result, expected)
	}
}

func TestFilterLogPreservesNonSensitiveData(t *testing.T) {
	input := `2026-11-25T10:30:00Z info message="Hello World" status=ok`
	expected := `2026-11-25T10:30:00Z info message="Hello World" status=ok`

	result := FilterLog([]byte(input))
	if string(result) != expected {
		t.Errorf("FilterLog() = %q, want %q", result, expected)
	}
}

func TestFilterLogMultipleSensitiveFields(t *testing.T) {
	input := `2026-11-25T10:30:00Z info ip=10.0.0.1 uuid=123e4567-e89b-12d3-a456-426614174000 action=test`
	expected := `2026-11-25T10:30:00Z info ip=[REDACTED] uuid=[REDACTED] action=test`

	result := FilterLog([]byte(input))
	if string(result) != expected {
		t.Errorf("FilterLog() = %q, want %q", result, expected)
	}
}

func TestFilterLogLinesAndBase64(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"keeps line breaks", "ip=10.0.0.1 a=1\nstatus=ok\n", "ip=[REDACTED] a=1\nstatus=ok\n"},
		{"single padding keeps delimiter", "token=QUJDREVGR0hJSktMTU5PUFFSU1RVVlc= next", "token=[REDACTED] next"},
		{"double padding keeps delimiter", "token=QUJDREVGR0hJSktMTU5PUFFSU1RVVg== next", "token=[REDACTED] next"},
		{"padding at end of line", "token=QUJDREVGR0hJSktMTU5PUFFSU1RVVg==\nnext", "token=[REDACTED]\nnext"},
		{"short base64 kept", "id=QUJDRA== next", "id=QUJDRA== next"},
		{"unpadded run kept", "path=/usr/local/share/gameserver next", "path=/usr/local/share/gameserver next"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(FilterLog([]byte(tc.input))); got != tc.want {
				t.Errorf("FilterLog(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
