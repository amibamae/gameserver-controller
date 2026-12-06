package workflow

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// The trusted release description in the provision profile is the only
// source of artifact pins. It comes from controller configuration (a signed
// release manifest), never from an adapter's game.release.describe output.
// A game.install result is accepted only when it reports exactly one verified
// result for every pinned artifact, with the pinned checksum as both the
// expected and the observed checksum.

// validateProvisionRelease requires a schema-valid trusted release
// description for the selected game adapter and release, with complete
// artifact pins.
func (w *ServerProvisionWorkflow) validateProvisionRelease(plan provisionPlan) error {
	if w.schemas.ValidateJSON("urn:gameserver-controller:"+w.schemas.ProtocolVersion()+":game:release-describe-output", plan.profile.GameReleaseDescription) != nil {
		return errors.New("trusted target game release metadata failed schema validation")
	}
	if !provisionReleaseDescribes(plan.profile, plan.request) {
		return errors.New("trusted target release metadata does not match the selected game adapter and release")
	}
	_, err := provisionReleasePins(plan.profile.GameReleaseDescription)
	return err
}

// provisionReleasePins returns each pinned artifact ID with its checksum.
func provisionReleasePins(description json.RawMessage) (map[string]json.RawMessage, error) {
	var release struct {
		Artifacts []struct {
			ArtifactID string          `json:"artifact_id"`
			Checksum   json.RawMessage `json:"checksum"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(description, &release); err != nil {
		return nil, fmt.Errorf("decode trusted release artifact pins: %w", err)
	}
	if len(release.Artifacts) == 0 {
		return nil, errors.New("trusted release metadata pins no artifacts")
	}
	pins := make(map[string]json.RawMessage, len(release.Artifacts))
	for _, artifact := range release.Artifacts {
		if artifact.ArtifactID == "" || len(artifact.Checksum) == 0 {
			return nil, errors.New("trusted release metadata has an incomplete artifact pin")
		}
		if _, duplicate := pins[artifact.ArtifactID]; duplicate {
			return nil, fmt.Errorf("trusted release metadata pins artifact %q more than once", artifact.ArtifactID)
		}
		pins[artifact.ArtifactID] = artifact.Checksum
	}
	return pins, nil
}

// provisionInstallPinned reports whether the recorded game.install result
// installed the profile's exact release with every pinned artifact verified.
func provisionInstallPinned(operation store.OperationRecord, profile ServerProvisionProfile) bool {
	pins, err := provisionReleasePins(profile.GameReleaseDescription)
	if err != nil {
		return false
	}
	var out struct {
		ReleaseID       string                  `json:"release_id"`
		ArtifactResults []installArtifactResult `json:"artifact_results"`
	}
	if json.Unmarshal(operationStep(operation, provisionInstallStep).Output, &out) != nil {
		return false
	}
	return out.ReleaseID == profile.GameReleaseID && installResultsMatchPins(out.ArtifactResults, pins)
}

// installResultsMatchPins requires exactly one verified result per pin and
// no result for an artifact the release does not pin.
func installResultsMatchPins(results []installArtifactResult, pins map[string]json.RawMessage) bool {
	if len(results) != len(pins) {
		return false
	}
	seen := make(map[string]bool, len(results))
	for _, item := range results {
		pinned, ok := pins[item.ArtifactID]
		if !ok || seen[item.ArtifactID] || !installResultMatchesPin(item, pinned) {
			return false
		}
		seen[item.ArtifactID] = true
	}
	return true
}

func installResultMatchesPin(item installArtifactResult, pinned json.RawMessage) bool {
	return item.Result == "verified" && equalJSON(item.Expected, pinned) && equalJSON(item.Observed, pinned)
}
