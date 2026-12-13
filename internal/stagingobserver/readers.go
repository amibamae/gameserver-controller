package stagingobserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// NewSystemd exposes a single exact unit inspection. A successful inspect
// callback confirms the pinned release's unit is loaded and stopped.
func NewSystemd(protocolVersion string, pins Pins, inspect func(context.Context) error) (adapter.Implementation, error) {
	if err := validatePins(protocolVersion, pins); err != nil {
		return nil, err
	}
	if inspect == nil {
		return nil, errors.New("staging systemd inspection callback is required")
	}
	return &observer{
		pins: pins,
		capability: capability{
			adapterID: pins.ExecutionAdapterID, category: adapter.CategoryExecution, title: "Staging systemd observer",
			name: "execution.unit.inspect", version: "2", schemaStem: "execution:systemd-unit-inspect", permission: "runtime.inspect",
		},
		input: map[string]any{"unit_ref": pins.resource(pins.ExecutionAdapterID, "systemd-unit", pins.UnitID)},
		observe: func(ctx context.Context) (map[string]any, error) {
			if err := inspect(ctx); err != nil {
				return nil, errors.New("staging systemd inspection failed")
			}
			return map[string]any{"target": pins.target(), "state": "stopped", "release_ref": pins.ReleaseID}, nil
		},
	}, nil
}

// NewPaper exposes a single exact installation validation. The callback reads
// installed files for this release and returns only their SHA-256 digests.
func NewPaper(protocolVersion string, pins Pins, expected map[string]string, observe func(context.Context) (map[string]string, error)) (adapter.Implementation, error) {
	if err := validatePins(protocolVersion, pins); err != nil {
		return nil, err
	}
	if observe == nil {
		return nil, errors.New("staging Paper observation callback is required")
	}
	digests, err := normalizePins(expected)
	if err != nil {
		return nil, err
	}
	return &observer{
		pins: pins,
		capability: capability{
			adapterID: pins.GameAdapterID, category: adapter.CategoryGame, title: "Staging Paper observer",
			name: "game.validate_installation", version: "1", schemaStem: "game:validate-installation", permission: "game.inspect",
		},
		input:   map[string]any{"target": pins.target(), "release_id": pins.ReleaseID},
		observe: paperEvidence(digests, observe),
	}, nil
}

func normalizePins(expected map[string]string) (map[string]string, error) {
	if len(expected) == 0 || len(expected) > 256 {
		return nil, errors.New("staging Paper observation requires 1 to 256 pinned artifacts")
	}
	pins := make(map[string]string, len(expected))
	for id, digest := range expected {
		if !validArtifactID(id) || !validDigest(digest) {
			return nil, errors.New("staging Paper observation requires valid artifact IDs and SHA-256 digests")
		}
		pins[id] = strings.ToLower(digest)
	}
	return pins, nil
}

func validArtifactID(id string) bool {
	const maxCharacters = 160
	return validIdentity(id, maxCharacters*utf8.UTFMax) && utf8.RuneCountInString(id) <= maxCharacters
}
func validDigest(digest string) bool {
	if len(digest) != 2*sha256.Size {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func paperEvidence(expected map[string]string, observe func(context.Context) (map[string]string, error)) func(context.Context) (map[string]any, error) {
	ids := slices.Sorted(maps.Keys(expected))
	return func(ctx context.Context) (map[string]any, error) {
		observed, err := observe(ctx)
		if err != nil {
			return nil, errors.New("staging Paper observation failed")
		}
		checks, err := matchArtifacts(ids, expected, observed)
		if err != nil {
			return nil, err
		}
		return map[string]any{"validation_result": "valid", "artifact_results": checks}, nil
	}
}

type artifactVerification struct {
	ID       string   `json:"artifact_id"`
	Result   string   `json:"result"`
	Expected checksum `json:"expected_checksum"`
	Observed checksum `json:"observed_checksum"`
}

type checksum struct {
	Algorithm string `json:"algorithm"`
	Digest    string `json:"digest"`
}

func matchArtifacts(ids []string, expected, observed map[string]string) ([]artifactVerification, error) {
	if len(observed) != len(ids) {
		return nil, errors.New("staging Paper artifact set does not match the pinned release")
	}
	checks := make([]artifactVerification, 0, len(ids))
	for _, id := range ids {
		digest, found := observed[id]
		if !found {
			return nil, errors.New("staging Paper artifact set does not match the pinned release")
		}
		if !validDigest(digest) || !strings.EqualFold(digest, expected[id]) {
			return nil, errors.New("staging Paper artifact digest does not match the pinned release")
		}
		checks = append(checks, artifactVerification{
			ID: id, Result: "verified",
			Expected: checksum{Algorithm: "sha256", Digest: expected[id]},
			Observed: checksum{Algorithm: "sha256", Digest: strings.ToLower(digest)},
		})
	}
	return checks, nil
}
