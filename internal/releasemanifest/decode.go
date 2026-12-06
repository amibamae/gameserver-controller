package releasemanifest

import (
	"encoding/json"
	"fmt"

	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// FormatV1 is the only manifest format this package accepts.
const FormatV1 = "gameserver-controller.release-manifest.v1"

type envelope struct {
	Manifest   json.RawMessage   `json:"manifest"`
	Signatures []json.RawMessage `json:"signatures"`
}

type signatureEntry struct {
	KeyID     string `json:"key_id"`
	Algorithm string `json:"algorithm"`
	Signature string `json:"signature"`
}

type manifestBody struct {
	Format   string            `json:"format"`
	Releases []json.RawMessage `json:"releases"`
}

var (
	envelopeMembers  = memberSet("manifest", "signatures")
	signatureMembers = memberSet("key_id", "algorithm", "signature")
	manifestMembers  = memberSet("format", "releases")
)

func memberSet(names ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}

// decodeObject decodes one JSON object into destination. It rejects duplicate
// member names, trailing data and any member outside allowed. Member names
// must match exactly, which closes the case-insensitive matching that
// encoding/json would otherwise apply. Raw members keep their exact bytes.
func decodeObject(what string, data []byte, allowed map[string]struct{}, destination any) error {
	value, err := schemaregistry.ParseStrictJSON(data)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrInvalidManifest, what, err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: %s must be a JSON object", ErrInvalidManifest, what)
	}
	for name := range object {
		if _, known := allowed[name]; !known {
			return fmt.Errorf("%w: %s has unknown member %q", ErrInvalidManifest, what, name)
		}
	}
	if err := json.Unmarshal(data, destination); err != nil {
		// The decoder's own text differs between Go releases, so report a
		// fixed message; member names were already checked above.
		return fmt.Errorf("%w: %s has a member of the wrong JSON type", ErrInvalidManifest, what)
	}
	return nil
}

// decodeEnvelope decodes the envelope and its signature entries. It rejects a
// missing manifest, an empty signature list and repeated key IDs.
func decodeEnvelope(data []byte) (envelope, []signatureEntry, error) {
	var env envelope
	if err := decodeObject("envelope", data, envelopeMembers, &env); err != nil {
		return envelope{}, nil, err
	}
	if len(env.Manifest) == 0 {
		return envelope{}, nil, fmt.Errorf("%w: envelope has no manifest", ErrInvalidManifest)
	}
	if len(env.Signatures) == 0 {
		return envelope{}, nil, fmt.Errorf("%w: envelope has no signatures", ErrInvalidManifest)
	}
	entries, err := decodeSignatureEntries(env.Signatures)
	if err != nil {
		return envelope{}, nil, err
	}
	return env, entries, nil
}

func decodeSignatureEntries(raw []json.RawMessage) ([]signatureEntry, error) {
	entries := make([]signatureEntry, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, item := range raw {
		var entry signatureEntry
		if err := decodeObject(fmt.Sprintf("signature %d", i), item, signatureMembers, &entry); err != nil {
			return nil, err
		}
		if _, duplicate := seen[entry.KeyID]; duplicate {
			return nil, fmt.Errorf("%w: more than one signature for key %q", ErrInvalidManifest, entry.KeyID)
		}
		seen[entry.KeyID] = struct{}{}
		entries = append(entries, entry)
	}
	return entries, nil
}

// decodeManifestBody decodes the signed manifest member and checks its format
// and that it lists at least one release.
func decodeManifestBody(data []byte) (manifestBody, error) {
	var body manifestBody
	if err := decodeObject("manifest", data, manifestMembers, &body); err != nil {
		return manifestBody{}, err
	}
	if body.Format != FormatV1 {
		return manifestBody{}, fmt.Errorf("%w: format %q is not %q", ErrInvalidManifest, body.Format, FormatV1)
	}
	if len(body.Releases) == 0 {
		return manifestBody{}, fmt.Errorf("%w: manifest lists no releases", ErrInvalidManifest)
	}
	return body, nil
}
