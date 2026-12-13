package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/wasabistorage"
)

func TestWasabiBackupCommandRequiresExplicitRoleAndPaths(t *testing.T) {
	const help = "Usage of controller wasabi-backup promote:"
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"wasabi-backup", "promote", "--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), help) {
		t.Fatalf("missing help: %q", stderr.String())
	}
	if err := run(t.Context(), []string{"wasabi-backup", "delete"}, &stdout, &stderr); err == nil ||
		err.Error() != "wasabi-backup requires promote or restore" {
		t.Fatalf("unexpected action refusal: %v", err)
	}
}

func TestWriteNewBackupFilePublishesOnlyVerifiedBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup")
	refused := errors.New("test verification failed")
	err := writeNewBackupFile(path, func(out *os.File) error {
		if _, err := out.WriteString("unverified bytes"); err != nil {
			return err
		}
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("verification error = %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed verification published its output: %v", err)
	}
	if err := writeNewBackupFile(path, func(out *os.File) error {
		_, err := out.WriteString("protected backup")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	neverCalled := func(*os.File) error {
		t.Fatal("attempted an operation for an existing receipt")
		return nil
	}
	if err := writeNewBackupFile(path, neverCalled); err == nil || err.Error() != "backup output must be a new file" {
		t.Fatalf("existing receipt refusal = %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "protected backup" {
		t.Fatalf("protected output = %q, %v", raw, err)
	}
}

func TestWasabiBackupRefusesToReuseIntentForAnotherUpload(t *testing.T) {
	command := wasabiBackupCommand{region: "us-east-1", endpoint: "https://s3.wasabisys.com", output: filepath.Join(t.TempDir(), "receipt.json")}
	pending := wasabiBackupIntentFile{
		Region: command.region, Endpoint: command.endpoint,
		Intent: wasabistorage.ProtectedBackupIntent{Upload: wasabistorage.BackupUpload{InstanceID: "old"}},
	}
	encoded, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(command.output+".pending", encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	// Reusing the receipt name for a different source must fail before the
	// implementation or any Wasabi credentials are needed.
	_, err = command.promote(t.Context(), nil, wasabistorage.BackupUpload{InstanceID: "new"})
	if err == nil || err.Error() != "existing backup intent does not match the selected upload and Wasabi endpoint" {
		t.Fatalf("changed source with pending copy = %v", err)
	}
}
