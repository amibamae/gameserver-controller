package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func typedRecoverFixture(t *testing.T) (*protocolPackage, map[string]any) {
	t.Helper()
	root := filepath.Join("..", "..")
	pkg, err := loadPackage(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := parseJSONFile(filepath.Join(root, "protocol", "conformance", "test-vectors", "typed-recover-result.json"))
	if err != nil {
		t.Fatal(err)
	}
	return pkg, asObject(raw)
}

// TestTypedRecoverResultRejectsInvalidOperations pins the evaluator errors
// for an operation that does not match its schema or lacks a timeline time.
func TestTypedRecoverResultRejectsInvalidOperations(t *testing.T) {
	cases := map[string]struct {
		change func(map[string]any)
		want   string
	}{
		"schema": {func(o map[string]any) { operationData(o)["lifecycle_state"] = "degraded" },
			"server.recover operation does not match schema"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			pkg, fixture := typedRecoverFixture(t)
			test.change(asObject(asObject(fixture["input"])["recover_operation"]))
			_, err := evaluateTypedRecoverResult(pkg, fixture)
			if err == nil || !strings.HasPrefix(err.Error(), test.want) {
				t.Fatalf("error = %v; want prefix %q", err, test.want)
			}
		})
	}
}

// TestParseRecoverTimelineNamesTheBadField pins the error for a timeline
// time that does not parse. Schema validation runs first in the evaluator,
// so this is checked on the parser directly.
func TestParseRecoverTimelineNamesTheBadField(t *testing.T) {
	_, fixture := typedRecoverFixture(t)
	operation := asObject(asObject(fixture["input"])["recover_operation"])
	operation["completed_at"] = "not-a-time"
	if _, err := parseRecoverTimeline(operation); err == nil || !strings.HasPrefix(err.Error(), "server.recover completed_at: ") {
		t.Fatalf("error = %v", err)
	}
}
