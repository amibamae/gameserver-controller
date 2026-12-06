package main

import (
	"strings"
	"testing"
)

func TestRetireCommandNeedsExplicitAgentAndShowsRetirement(t *testing.T) {
	dir := writeState(t, cleanState)
	env := map[string]string{envDir: dir, envAgent: "a2"}
	wantRun(t, runCLI(t, env, "retire"), 2, "", "coordination: retire needs --agent\n"+usageLine)
	result := runCLI(t, env, "retire", "--agent", "a1")
	if result.code != 0 {
		t.Fatalf("retire failed: %s", result.stderr)
	}
	wantRun(t, runCLI(t, env, "claim", "--agent", "a1", "--task-id", "T1"), 1, "",
		"coordination: agent \"a1\" is retired and cannot act\n")

	status := runCLI(t, env, "status")
	active, retired, found := strings.Cut(status.stdout, "RETIRED AGENT")
	if status.code != 0 || !found || hasRow(active, "a1 ") {
		t.Fatalf("status did not separate the retired agent: %s", status.stdout)
	}
	wantRows(t, active, "a2 available - - two")
	wantRows(t, retired, "a1 one")
	if validation := runCLI(t, env, "validate"); validation.code != 0 {
		t.Fatalf("retired registry did not validate: %s %s", validation.stdout, validation.stderr)
	}
	wantAuditEntries(t, dir, 1)
}
