package acceptance

import (
	"context"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// Requirement (protocol/conformance/requirements.md, Security): secret values
// are rejected in secret-reference fields. The acceptance validator checks a
// request's secret references against the published secret-reference schema,
// whose secret_ref must start with a URI scheme. A literal therefore fails,
// and the error must not repeat it.
//
// The schema accepts any scheme, so a URI that embeds credentials (for
// example https://user:password@host) passes this validator. Whether that
// counts as a literal is a protocol question; this test does not pin either
// answer.

// The schema library's error quotes the rejected value, so the validator
// reports only the index of the failing reference.
const secretReferenceSchemaProblem = "secret reference 0 does not match the protocol schema"

func TestRequestSecretReferencesRefuseLiteralsWithoutEchoingThem(t *testing.T) {
	validator := newSchemaValidator(t)
	cases := map[string]store.SecretReference{
		"bare literal":              {SecretRef: "hunter2-literal-secret", Purpose: "staging storage"},
		"access-key shaped literal": {SecretRef: "AKIAEXAMPLESECRETVALUE", Purpose: "staging storage"},
		"literal with a colon":      {SecretRef: "password:hunter2", Purpose: "staging storage"},
		"empty reference":           {SecretRef: "", Purpose: "staging storage"},
	}
	for name, reference := range cases {
		t.Run(name, func(t *testing.T) {
			request := validDefineRequest()
			request.RequestSnapshot.SecretRefs = []store.SecretReference{reference}
			err := validator.ValidateOperationRequest(context.Background(), request)
			if err == nil || err.Error() != secretReferenceSchemaProblem {
				t.Fatalf("err = %q, want %q", err, secretReferenceSchemaProblem)
			}
			if reference.SecretRef != "" && strings.Contains(err.Error(), reference.SecretRef) {
				t.Fatalf("the error repeats the rejected value %q", reference.SecretRef)
			}
		})
	}
	request := validDefineRequest()
	request.RequestSnapshot.SecretRefs = []store.SecretReference{{SecretRef: "systemd-credential://wasabi-staging-writer", Purpose: "staging storage"}}
	if err := validator.ValidateOperationRequest(context.Background(), request); err != nil {
		t.Fatalf("a real secret reference was refused: %v", err)
	}
}
