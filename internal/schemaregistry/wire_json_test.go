package schemaregistry

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestParseStrictJSONMatchesRawWireVector runs every case of the published
// raw-json-wire-interoperability vector through the parser the controller
// uses for wire JSON.
func TestParseStrictJSONMatchesRawWireVector(t *testing.T) {
	var vector struct {
		Input struct {
			Evaluations []struct {
				CaseID  string `json:"case_id"`
				WireHex string `json:"wire_hex"`
			} `json:"evaluations"`
		} `json:"input"`
		Expected struct {
			Evaluations []struct {
				CaseID   string `json:"case_id"`
				Accepted bool   `json:"accepted"`
			} `json:"evaluations"`
		} `json:"expected"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "raw-json-wire-interoperability.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	accepted := make(map[string]bool, len(vector.Expected.Evaluations))
	for _, evaluation := range vector.Expected.Evaluations {
		accepted[evaluation.CaseID] = evaluation.Accepted
	}
	if len(vector.Input.Evaluations) != len(accepted) || len(accepted) == 0 {
		t.Fatalf("vector has %d inputs and %d expectations", len(vector.Input.Evaluations), len(accepted))
	}
	for _, evaluation := range vector.Input.Evaluations {
		t.Run(evaluation.CaseID, func(t *testing.T) {
			wire, err := hex.DecodeString(evaluation.WireHex)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ParseStrictJSON(wire)
			if got, want := err == nil, accepted[evaluation.CaseID]; got != want {
				t.Fatalf("accepted = %v, want %v (error: %v)", got, want, err)
			}
		})
	}
}

// TestParseStrictJSONWireRuleMessages pins the error for each wire rule and
// the inputs at the edges of each rule.
func TestParseStrictJSONWireRuleMessages(t *testing.T) {
	tests := []struct {
		name string
		wire string
		want string
	}{
		{name: "invalid UTF-8", wire: "\"\xff\"", want: "invalid JSON text: invalid UTF-8"},
		{name: "lone high surrogate", wire: `"\uD800"`, want: "invalid JSON text: unpaired high surrogate escape"},
		{name: "high surrogate before another escape", wire: `"\uD800\n"`, want: "invalid JSON text: unpaired high surrogate escape"},
		{name: "high surrogate before a raw character", wire: `"\uD800x"`, want: "invalid JSON text: unpaired high surrogate escape"},
		{name: "lone low surrogate", wire: `"\uDC00"`, want: "invalid JSON text: unpaired low surrogate escape"},
		{name: "low surrogate in a member name", wire: `{"\udc00":1}`, want: "invalid JSON text: unpaired low surrogate escape"},
		{name: "overflowing number", wire: `[1e999]`, want: "invalid JSON text: number 1e999 is outside the binary64 range"},
		{name: "unsafe integer", wire: `{"n":9007199254740992}`, want: "invalid JSON text: integer 9007199254740992 exceeds the interoperable safe-integer range"},
		{name: "unsafe integer as exponent", wire: `-9.007199254740992e15`, want: "invalid JSON text: integer -9.007199254740992e15 exceeds the interoperable safe-integer range"},
		{name: "large integral exponent", wire: `1.5e300`, want: "invalid JSON text: integer 1.5e300 exceeds the interoperable safe-integer range"},
		{name: "paired surrogates", wire: `"😀"`},
		{name: "escaped backslash before u", wire: `"\\uD800"`},
		{name: "largest safe integer", wire: `-9007199254740991`},
		{name: "large non-integral number", wire: `9007199254740993.5`},
		{name: "tiny number", wire: `1e-300`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ParseStrictJSON([]byte(test.wire))
			if test.want == "" {
				if err != nil {
					t.Fatalf("ParseStrictJSON(%s) = %v, want success", test.wire, err)
				}
				return
			}
			if err == nil || err.Error() != test.want {
				t.Fatalf("ParseStrictJSON(%s) = %v, want %q", test.wire, err, test.want)
			}
			if !errors.Is(err, ErrInvalidJSONText) {
				t.Fatalf("error %v does not wrap ErrInvalidJSONText", err)
			}
		})
	}
}

// TestCheckWireTextLeavesMalformedEscapesToTheDecoder shows that an escape
// checkWireText cannot read as \uXXXX passes it, and that the decoder then
// rejects the text.
func TestCheckWireTextLeavesMalformedEscapesToTheDecoder(t *testing.T) {
	for _, wire := range []string{`"\`, `"\u12"`, `"\uZZZZ"`} {
		if err := checkWireText([]byte(wire)); err != nil {
			t.Fatalf("checkWireText(%s) = %v, want nil", wire, err)
		}
		if _, err := ParseStrictJSON([]byte(wire)); err == nil || errors.Is(err, ErrInvalidJSONText) {
			t.Fatalf("ParseStrictJSON(%s) = %v, want a decoder error", wire, err)
		}
	}
}
