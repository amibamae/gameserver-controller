package releasemanifest

import (
	"encoding/json"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// Release is one trusted release description from a verified manifest.
// Description holds the release's exact JSON bytes as they appear in the
// manifest; it is a valid game.release.describe output.
type Release struct {
	GameAdapterID string
	ReleaseID     string
	Description   json.RawMessage
}

type releaseKey struct {
	gameAdapterID string
	releaseID     string
}

type releaseIdentity struct {
	GameAdapterID string `json:"game_adapter_id"`
	ReleaseID     string `json:"release_id"`
	Artifacts     []struct {
		ArtifactID string `json:"artifact_id"`
	} `json:"artifacts"`
}

func releaseDescribeSchemaID(schemas *schemaregistry.Registry) string {
	return "urn:gameserver-controller:" + schemas.ProtocolVersion() + ":game:release-describe-output"
}

// indexReleases validates every release against the protocol schema and
// indexes them by (game adapter ID, release ID), rejecting repeated pairs.
func indexReleases(raw []json.RawMessage, schemas *schemaregistry.Registry) (map[releaseKey]Release, error) {
	schemaID := releaseDescribeSchemaID(schemas)
	index := make(map[releaseKey]Release, len(raw))
	for i, description := range raw {
		release, err := parseRelease(i, description, schemaID, schemas)
		if err != nil {
			return nil, err
		}
		key := releaseKey{gameAdapterID: release.GameAdapterID, releaseID: release.ReleaseID}
		if _, duplicate := index[key]; duplicate {
			return nil, fmt.Errorf("%w: release %q of game adapter %q is listed more than once", ErrInvalidManifest, release.ReleaseID, release.GameAdapterID)
		}
		index[key] = release
	}
	return index, nil
}

func parseRelease(index int, description json.RawMessage, schemaID string, schemas *schemaregistry.Registry) (Release, error) {
	if err := schemas.ValidateJSON(schemaID, description); err != nil {
		return Release{}, fmt.Errorf("%w: release %d: %v", ErrInvalidManifest, index, err)
	}
	var identity releaseIdentity
	if err := json.Unmarshal(description, &identity); err != nil {
		// Unreachable after schema validation; kept so a decoding failure
		// can never yield a release with empty identity fields.
		return Release{}, fmt.Errorf("%w: release %d: %v", ErrInvalidManifest, index, err)
	}
	if err := checkUniqueArtifacts(identity); err != nil {
		return Release{}, err
	}
	return Release{
		GameAdapterID: identity.GameAdapterID,
		ReleaseID:     identity.ReleaseID,
		Description:   append(json.RawMessage(nil), description...),
	}, nil
}

func checkUniqueArtifacts(identity releaseIdentity) error {
	seen := make(map[string]struct{}, len(identity.Artifacts))
	for _, artifact := range identity.Artifacts {
		if _, duplicate := seen[artifact.ArtifactID]; duplicate {
			return fmt.Errorf("%w: release %q repeats artifact ID %q", ErrInvalidManifest, identity.ReleaseID, artifact.ArtifactID)
		}
		seen[artifact.ArtifactID] = struct{}{}
	}
	return nil
}
