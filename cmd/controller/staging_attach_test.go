package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestStagingAttachCommandHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"staging-attach", "--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "Usage of controller staging-attach:") {
		t.Fatalf("unexpected staging attachment help: %q", stderr.String())
	}
}

func TestStagingAttachCommandRequiresExactArguments(t *testing.T) {
	for _, args := range [][]string{
		{"staging-attach"},
		{"staging-attach", "--config", "example.yaml"},
		{"staging-attach", "--server", "stage-paper"},
		{"staging-attach", "--config", "example.yaml", "--server", "stage-paper", "extra"},
	} {
		var stdout, stderr bytes.Buffer
		err := run(t.Context(), args, &stdout, &stderr)
		if err == nil || err.Error() != "staging-attach requires --config PATH and --server ID and accepts no positional arguments" {
			t.Fatalf("run(%v) = %v", args, err)
		}
		if stdout.Len() != 0 {
			t.Fatalf("argument refusal printed an attachment receipt")
		}
	}
}
