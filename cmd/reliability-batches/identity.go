package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const identityFile = "run.json"

// identity is what must stay the same for the results in one directory to
// belong to one run. Binary covers the source, the Go version, the platform
// and the build flags together.
type identity struct {
	Trials   int    `json:"trials"`
	Batch    int    `json:"batch"`
	Seed     uint64 `json:"seed"`
	Revision string `json:"revision"`
	Binary   string `json:"binary_sha256"`
}

// claim records the run's identity in a new directory, and refuses a
// directory that holds another run.
func (r runner) claim() error {
	want := identity{Trials: r.Trials, Batch: r.Batch, Seed: r.Seed, Revision: r.revision, Binary: r.binary}
	path := filepath.Join(r.Dir, identityFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r.writeIdentity(path, want)
	}
	if err != nil {
		return fmt.Errorf("read the run's identity: %w", err)
	}
	var had identity
	if err := json.Unmarshal(data, &had); err != nil {
		return fmt.Errorf("read the run's identity %s: %w", path, err)
	}
	return had.refuse(want)
}

func (r runner) writeIdentity(path string, id identity) error {
	batches, err := filepath.Glob(filepath.Join(r.Dir, "batch-*"))
	if err != nil {
		return fmt.Errorf("look for an earlier run: %w", err)
	}
	if len(batches) > 0 {
		return fmt.Errorf("-dir holds %d batch files but no %s; use another -dir", len(batches), identityFile)
	}
	data, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	if err := writeDurably(path, append(data, '\n')); err != nil {
		return fmt.Errorf("record the run's identity: %w", err)
	}
	return nil
}

func (had identity) refuse(want identity) error {
	for _, field := range []struct {
		name      string
		had, want any
	}{
		{"-trials", had.Trials, want.Trials},
		{"-batch", had.Batch, want.Batch},
		{"-seed", had.Seed, want.Seed},
		{"commit", had.Revision, want.Revision},
		{"test binary", had.Binary, want.Binary},
	} {
		if field.had != field.want {
			return fmt.Errorf("-dir holds a run with %s %v, not %v; use the same one or another -dir", field.name, field.had, field.want)
		}
	}
	return nil
}
