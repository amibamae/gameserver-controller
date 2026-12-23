//go:build linux

package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func TestListCommandsPrintTheStoredKeysAndApprovals(t *testing.T) {
	path := listFixture(t)
	for field, command := range map[string]func([]string, io.Writer, io.Writer, bool, int) error{
		"api_keys": runKeyCommand, "approvals": runApprovalCommand,
	} {
		var stdout, stderr bytes.Buffer
		if err := command([]string{"list", "--database", path}, &stdout, &stderr, true, 0); err != nil {
			t.Fatalf("list %s: %v; stderr=%s", field, err, stderr.String())
		}
		if !strings.Contains(stdout.String(), `"`+field+`"`) || strings.Count(stdout.String(), `"state": "`) != 5 {
			t.Fatalf("list %s = %s, want all five records", field, stdout.String())
		}
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	const want = "controller database has group or world permissions; restrict it before managing keys"
	if err := runKeyCommand([]string{"list", "--database", path}, io.Discard, io.Discard, true, 0); err == nil || err.Error() != want {
		t.Fatalf("list of a shared database = %v, want %q", err, want)
	}
}
