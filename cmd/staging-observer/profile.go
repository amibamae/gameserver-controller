package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/stagingobserver"
	"github.com/amibamae/gameserver-controller/internal/stagingpaper"
	"github.com/amibamae/gameserver-controller/internal/stagingsystemd"
)

const (
	maxProfileSize   = 256 << 10
	maxMachineIDSize = 64
)

var profileKey = regexp.MustCompile("^[a-z][a-z0-9_]*$")

type observerProfile struct {
	SchemaVersion  int                  `json:"schema_version"`
	Classification string               `json:"classification"`
	MachineID      string               `json:"machine_id"`
	Target         stagingobserver.Pins `json:"target"`
	Paper          stagingpaper.Config  `json:"paper"`
}

func loadProfile(path string) (observerProfile, error) {
	data, err := readRegularFile(path, maxProfileSize)
	if err != nil {
		return observerProfile{}, errors.New("could not read a bounded regular staging observer profile")
	}
	var profile observerProfile
	if err := decodeProfile(data, &profile); err != nil {
		return observerProfile{}, errors.New("staging observer profile must be strict JSON with known fields")
	}
	if profile.SchemaVersion != 1 || profile.Classification != "staging" {
		return observerProfile{}, errors.New("staging observer requires a version 1 staging profile")
	}
	if !validMachineID(profile.MachineID) {
		return observerProfile{}, errors.New("staging observer profile requires a valid guest machine ID")
	}
	return profile, nil
}

func decodeProfile(data []byte, profile *observerProfile) error {
	// Go matches JSON keys to struct fields case-insensitively. Admit only
	// canonical lowercase ASCII field names before decoding the typed data.
	var shape any
	if err := json.Unmarshal(data, &shape); err != nil {
		return err
	}
	if !canonicalProfileKeys(shape) {
		return errors.New("profile keys must use lowercase ASCII")
	}
	return schemaregistry.DecodeStrictJSON(data, profile)
}

func canonicalProfileKeys(shape any) bool {
	switch value := shape.(type) {
	case map[string]any:
		for key, nested := range value {
			if !profileKey.MatchString(key) || !canonicalProfileKeys(nested) {
				return false
			}
		}
	case []any:
		for _, nested := range value {
			if !canonicalProfileKeys(nested) {
				return false
			}
		}
	}
	return true
}
func validMachineID(value string) bool {
	if len(value) != 32 || value == strings.Repeat("0", 32) || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (p observerProfile) verifyMachine(path string) error {
	data, err := readRegularFile(path, maxMachineIDSize)
	if err != nil {
		return errors.New("staging observer could not read the guest machine ID")
	}
	if strings.TrimSuffix(string(data), "\n") != p.MachineID {
		return errors.New("staging observer profile does not match the guest machine ID")
	}
	return nil
}

// readRegularFile bounds reads from the trusted guest configuration directory.
// Pin the opened file to the admission check before reading.
func readRegularFile(path string, limit int64) (_ []byte, readErr error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() > limit {
		return nil, errors.New("expected a bounded regular file")
	}
	file, err := openObserverFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { readErr = errors.Join(readErr, file.Close()) }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("regular file was replaced before opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("regular file exceeded the observation limit")
	}
	return data, nil
}

func (p observerProfile) implementation(component, version string) (adapter.Implementation, error) {
	if component == "systemd" {
		probe, err := stagingsystemd.New(stagingsystemd.Config{
			UnitID: p.Target.UnitID, ReleaseID: p.Target.ReleaseID, WorkingDirectory: p.Paper.Root,
		})
		if err != nil {
			return nil, err
		}
		return stagingobserver.NewSystemd(version, p.Target, probe.Observe)
	}
	probe, err := stagingpaper.New(p.Paper)
	if err != nil {
		return nil, err
	}
	expected := make(map[string]string, len(p.Paper.Artifacts))
	for _, artifact := range p.Paper.Artifacts {
		expected[artifact.ID] = artifact.SHA256
	}
	return stagingobserver.NewPaper(version, p.Target, expected, probe.Observe)
}
