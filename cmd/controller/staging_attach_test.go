package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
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

func TestStagingAttachStatusRejectsConfirmation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args := []string{"staging-attach", "--status", "--confirm", "fixture", "--config", "unused.yaml", "--server", "stage-paper"}
	err := run(t.Context(), args, &stdout, &stderr)
	if err == nil || err.Error() != "staging-attach --status cannot be combined with --confirm" {
		t.Fatalf("status with confirmation = %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatal("conflicting status flags printed a receipt")
	}
}

func TestStagingAttachStatusUsesReadOnlyLookupFromCLI(t *testing.T) {
	const fixture = `schema_version: 1
controller:
  mode: local
  state_store: {type: bbolt, path: ./absent.db}
  audit: {enabled: true, destination: local}
  defaults: {operation_timeout: 1m, retry_limit: 1}
adapters:
  - {id: hosting.proxmox, category: hosting}
  - {id: storage.staging, category: storage}
  - {id: execution.staging, category: execution}
  - {id: game.paper, category: game}
environments:
  - {id: unused-production, classification: production, production_backup_access: read_write}
  - {id: staging, classification: staging, production_backup_access: none}
servers:
  - id: stage-paper
    environment_id: staging
    adapters: {hosting: hosting.proxmox, storage: storage.staging, execution: execution.staging, game: game.paper}
    lifecycle:
      require_verified_backup_before_destroy: true
      require_approval_for_destroy: true
    staging_attachment:
      endpoint: https://pve.example.invalid:8006
      node: stage-node
      vm_id: 101
      vm_name: stage-paper
      unit_id: paper-stage.service
      release_id: paper-stage-1
      proxmox_token_ref: systemd-credential://test-stage
`
	directory := t.TempDir()
	path := filepath.Join(directory, "controller.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"staging-attach", "--status", "--config", path, "--server", "stage-paper"}
	err := run(t.Context(), args, &stdout, &stderr)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "open read-only operation store: ") {
		t.Fatalf("status CLI with no store = %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatal("status printed evidence for a missing database")
	}
	if _, err := os.Stat(filepath.Join(directory, "absent.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status CLI created the missing database: %v", err)
	}
}
