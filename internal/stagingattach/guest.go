package stagingattach

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

const (
	guestVerificationTimeout = 15 * time.Second
	guestObservationSkew     = 2 * time.Second
)

// GuestPins names the exact configured guest and the artifact digests from its
// trusted, verified release manifest.
type GuestPins struct {
	ServerID           string
	EnvironmentID      string
	HostingAdapterID   string
	ExecutionAdapterID string
	GameAdapterID      string
	InstanceID         string
	UnitID             string
	ReleaseID          string
	Artifacts          map[string]string
}

type guestResourceRef struct {
	AdapterID     string `json:"adapter_id"`
	EnvironmentID string `json:"environment_id"`
	Kind          string `json:"resource_kind"`
	ID            string `json:"external_id"`
}

type guestTarget struct {
	ServerID      string           `json:"server_id"`
	EnvironmentID string           `json:"environment_id"`
	InstanceRef   guestResourceRef `json:"instance_ref"`
}

type guestUnitInput struct {
	UnitRef guestResourceRef `json:"unit_ref"`
}

type guestUnitObservation struct {
	guestUnitInput
	Target     guestTarget `json:"target"`
	ReleaseRef string      `json:"release_ref"`
	State      string      `json:"state"`
	ObservedAt time.Time   `json:"observed_at"`
}

type guestInstallationInput struct {
	Target    guestTarget `json:"target"`
	ReleaseID string      `json:"release_id"`
}

type guestInstallationObservation struct {
	guestInstallationInput
	Result     string               `json:"validation_result"`
	Artifacts  []guestArtifactCheck `json:"artifact_results"`
	ObservedAt time.Time            `json:"observed_at"`
}

type guestArtifactCheck struct {
	ID       string        `json:"artifact_id"`
	Result   string        `json:"result"`
	Expected guestChecksum `json:"expected_checksum"`
	Observed guestChecksum `json:"observed_checksum"`
}

type guestChecksum struct {
	Algorithm string `json:"algorithm"`
	Digest    string `json:"digest"`
}

type guestProbe struct {
	adapterID  string
	category   adapter.Category
	name       string
	version    string
	schemaStem string
}

type guestVerifier struct {
	registry *adapter.Registry
	scope    adapter.RequestContext
}

// VerifyGuest requires current, exact evidence of a stopped execution unit
// and the signed release's installed artifacts. The attachment coordinator
// supplies the isolated staging target and verifies hosting separately.
func VerifyGuest(ctx context.Context, registry *adapter.Registry, pins GuestPins) error {
	if ctx == nil || registry == nil {
		return errors.New("guest verification requires a context and adapter registry")
	}
	if !validGuestArtifactPins(pins.Artifacts) {
		return errors.New("guest verification requires pinned release artifact SHA-256 digests")
	}

	unit := guestProbe{pins.ExecutionAdapterID, adapter.CategoryExecution,
		"execution.unit.inspect", "2", "execution:systemd-unit-inspect"}
	game := guestProbe{pins.GameAdapterID, adapter.CategoryGame,
		"game.validate_installation", "1", "game:validate-installation"}
	for _, probe := range []guestProbe{unit, game} {
		if !probe.advertisedBy(registry) {
			return fmt.Errorf("guest verification requires the exact read-only %s capability", probe.name)
		}
	}

	ctx, cancel := context.WithTimeout(ctx, guestVerificationTimeout)
	defer cancel()
	// The child context always carries a deadline, bounded by the caller's.
	deadline, _ := ctx.Deadline()
	verifier := guestVerifier{registry: registry, scope: adapter.RequestContext{
		ServerID: pins.ServerID, EnvironmentID: pins.EnvironmentID, Deadline: deadline.UTC(),
		CorrelationID: "staging-guest-" + rand.Text(),
	}}
	target := guestTarget{
		ServerID: pins.ServerID, EnvironmentID: pins.EnvironmentID,
		InstanceRef: guestResourceRef{pins.HostingAdapterID, pins.EnvironmentID, "instance", pins.InstanceID},
	}
	unitInput := guestUnitInput{
		UnitRef: guestResourceRef{pins.ExecutionAdapterID, pins.EnvironmentID, "systemd-unit", pins.UnitID},
	}
	installation := guestInstallationInput{Target: target, ReleaseID: pins.ReleaseID}
	if err := verifier.verifyStoppedUnit(ctx, unit, unitInput, installation); err != nil {
		return err
	}
	return verifier.verifyInstallation(ctx, game, installation, pins.Artifacts)
}

func (probe guestProbe) advertisedBy(registry *adapter.Registry) bool {
	desc, err := registry.Descriptor(probe.adapterID)
	if err != nil || desc.AdapterID != probe.adapterID || desc.Category != probe.category {
		return false
	}
	base := "urn:gameserver-controller:" + registry.ProtocolVersion() + ":" + probe.schemaStem
	for _, capability := range desc.Capabilities {
		if capability.Name != probe.name {
			continue
		}
		return capability.Version == probe.version && !capability.Mutating &&
			capability.InputSchemaURI == base+"-input" && capability.OutputSchemaURI == base+"-output"
	}
	return false
}

func (v guestVerifier) verifyStoppedUnit(ctx context.Context, probe guestProbe, input guestUnitInput, installation guestInstallationInput) error {
	var observed guestUnitObservation
	window, err := v.invoke(ctx, probe, input, &observed)
	if err != nil {
		return err
	}
	if observed.UnitRef != input.UnitRef || observed.Target != installation.Target || observed.ReleaseRef != installation.ReleaseID {
		return errors.New("guest unit observation does not match the pinned unit, target, and release")
	}
	if !window.contains(observed.ObservedAt) || observed.State != "stopped" {
		return errors.New("guest unit inspection did not freshly confirm a stopped unit")
	}
	return nil
}

func (v guestVerifier) verifyInstallation(ctx context.Context, probe guestProbe, input guestInstallationInput, artifacts map[string]string) error {
	var observed guestInstallationObservation
	window, err := v.invoke(ctx, probe, input, &observed)
	if err != nil {
		return err
	}
	if observed.guestInstallationInput != input {
		return errors.New("guest installation observation does not match the pinned target and release")
	}
	if !window.contains(observed.ObservedAt) || observed.Result != "valid" {
		return errors.New("guest installation validation did not freshly confirm a valid release")
	}
	if !verifiedGuestArtifacts(artifacts, observed.Artifacts) {
		return errors.New("guest installation does not verify the exact pinned release artifacts")
	}
	return nil
}

type guestObservationWindow struct {
	started  time.Time
	received time.Time
}

func (w guestObservationWindow) contains(observed time.Time) bool {
	return !observed.Before(w.started.Add(-guestObservationSkew)) &&
		!observed.After(w.received.Add(guestObservationSkew))
}

func (v guestVerifier) invoke(ctx context.Context, probe guestProbe, input, output any) (guestObservationWindow, error) {
	encoded, err := json.Marshal(input)
	if err != nil {
		return guestObservationWindow{}, fmt.Errorf("could not encode %s request", probe.name)
	}
	scope := v.scope
	scope.RequestID = scope.CorrelationID + "-" + probe.name
	request := adapter.InvokeRequest{
		JSONRPC: "2.0", ID: scope.RequestID, Method: "adapter.invoke",
		Params: adapter.InvokeParams{
			ProtocolVersion: v.registry.ProtocolVersion(), Capability: probe.name,
			RequestContext: scope, Input: encoded,
		},
	}
	started := time.Now()
	response, err := v.registry.Invoke(ctx, probe.adapterID, request)
	window := guestObservationWindow{started: started, received: time.Now()}
	// Registry errors can contain adapter diagnostics or sensitive values, so
	// the error text here names only the expected capability.
	if err != nil || ctx.Err() != nil || response.Result.Outcome != adapter.OutcomeCompleted {
		return guestObservationWindow{}, fmt.Errorf("%s did not return a valid completed observation", probe.name)
	}
	if !window.contains(response.Result.ObservedAt) || json.Unmarshal(response.Result.Output, output) != nil {
		return guestObservationWindow{}, fmt.Errorf("%s did not return a valid completed observation", probe.name)
	}
	return window, nil
}

func validGuestArtifactPins(pins map[string]string) bool {
	if len(pins) == 0 || len(pins) > 256 {
		return false
	}
	for id, digest := range pins {
		if id == "" || len(digest) != sha256.Size*2 {
			return false
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return false
		}
	}
	return true
}

func verifiedGuestArtifacts(pins map[string]string, checks []guestArtifactCheck) bool {
	if len(checks) != len(pins) {
		return false
	}
	seen := make(map[string]struct{}, len(checks))
	for _, check := range checks {
		digest, pinned := pins[check.ID]
		_, duplicate := seen[check.ID]
		if !pinned || duplicate || !check.verifies(digest) {
			return false
		}
		seen[check.ID] = struct{}{}
	}
	return true
}

func (check guestArtifactCheck) verifies(digest string) bool {
	return check.Result == "verified" && check.Expected.matches(digest) && check.Observed.matches(digest)
}

func (checksum guestChecksum) matches(digest string) bool {
	return checksum.Algorithm == "sha256" && strings.EqualFold(checksum.Digest, digest)
}
