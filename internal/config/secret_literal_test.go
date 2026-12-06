package config

import (
	"strings"
	"testing"
)

// Requirement (protocol/conformance/requirements.md, Security): secret values
// are rejected in secret-reference fields. security.md section 5: reject
// literal values where a secret reference is required, and keep secrets out of
// errors.
//
// The controller configuration is where an operator supplies secret
// references. Each value below is a secret, or carries one, in a secret_ref
// field. Parse must refuse it with the exact problem and must not repeat the
// value, or any part of it, in the error.

const secretLiteralProblem = "configuration is invalid:\n - adapters[4].secret_refs.server_password.secret_ref must reference a systemd credential as systemd-credential://NAME"

func TestSecretReferenceFieldsRefuseSecretValuesWithoutEchoingThem(t *testing.T) {
	cases := map[string]struct {
		value   string
		secrets []string
	}{
		"bare literal":                     {"hunter2-literal-secret", []string{"hunter2"}},
		"access-key shaped literal":        {"AKIAEXAMPLESECRETVALUE", []string{"AKIAEXAMPLESECRETVALUE"}},
		"URI with credentials":             {"https://user:p4ssw0rd@example.com/vault", []string{"p4ssw0rd", "user:"}},
		"credential scheme with userinfo":  {"systemd-credential://user:p4ssw0rd@host", []string{"p4ssw0rd"}},
		"credential scheme with a literal": {"systemd-credential://hunter2 secret", []string{"hunter2"}},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			input := strings.Replace(validConfig, "systemd-credential://example-game-server-password", test.value, 1)
			_, err := Parse(strings.NewReader(input))
			if err == nil || err.Error() != secretLiteralProblem {
				t.Fatalf("Parse error = %v, want %q", err, secretLiteralProblem)
			}
			for _, secret := range test.secrets {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("the error repeats %q from the rejected value", secret)
				}
			}
		})
	}
}
