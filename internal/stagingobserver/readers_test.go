package stagingobserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

func TestPaperObserverRequiresExactArtifactSetAndDigests(t *testing.T) {
	const (
		setError    = "staging Paper artifact set does not match the pinned release"
		digestError = "staging Paper artifact digest does not match the pinned release"
	)
	tests := []struct {
		name     string
		observed map[string]string
		want     string
	}{
		{"missing", nil, setError},
		{"extra", map[string]string{"paper": testDigest, "other": testDigest}, setError},
		{"substituted", map[string]string{"other": testDigest}, setError},
		{"wrong", map[string]string{"paper": strings.Repeat("b", 64)}, digestError},
		{"short", map[string]string{"paper": "aaaa"}, digestError},
		{"non-hex", map[string]string{"paper": strings.Repeat("g", 64)}, digestError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			game := requireObserver(t, func() (adapter.Implementation, error) {
				return NewPaper(supportedProtocol, testPins(), map[string]string{"paper": testDigest}, func(context.Context) (map[string]string, error) {
					return test.observed, nil
				})
			})
			assertInvocationError(t, game, t.Context(), requestFor(gameAction, testGameInput()), test.want)
		})
	}
}

func TestPaperObserverCopiesPinsAndNormalizesDigests(t *testing.T) {
	expected := map[string]string{"paper": strings.ToUpper(testDigest)}
	game := requireObserver(t, func() (adapter.Implementation, error) {
		return NewPaper(supportedProtocol, testPins(), expected, func(context.Context) (map[string]string, error) {
			return map[string]string{"paper": strings.ToUpper(testDigest)}, nil
		})
	})

	expected["paper"] = strings.Repeat("f", 64)
	request := requestFor(gameAction, testGameInput())
	started := time.Now()
	response, err := game.Invoke(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if response.ID != request.ID || response.Result.Outcome != adapter.OutcomeCompleted {
		t.Fatalf("invalid response envelope: %+v", response)
	}
	checkPaperEvidence(t, response.Result, started)
}

func checkPaperEvidence(t *testing.T, result adapter.InvokeResult, started time.Time) {
	t.Helper()
	var output struct {
		Result     string                 `json:"validation_result"`
		Artifacts  []artifactVerification `json:"artifact_results"`
		ObservedAt time.Time              `json:"observed_at"`
	}
	if err := json.Unmarshal(result.Output, &output); err != nil {
		t.Fatal(err)
	}
	if output.Result != "valid" || len(output.Artifacts) != 1 || !output.ObservedAt.Equal(result.ObservedAt) {
		t.Fatalf("invalid Paper evidence: %+v", output)
	}
	if output.ObservedAt.Before(started) || output.ObservedAt.After(time.Now()) {
		t.Fatalf("observation timestamp fell outside the call: %v", output.ObservedAt)
	}
	check := checksum{Algorithm: "sha256", Digest: testDigest}
	want := artifactVerification{ID: "paper", Result: "verified", Expected: check, Observed: check}
	if output.Artifacts[0] != want {
		t.Fatalf("artifact check = %+v, want %+v", output.Artifacts[0], want)
	}
}

func TestObserverRejectsInvalidGuestPins(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Pins)
		want   string
	}{
		{"server", func(p *Pins) { p.ServerID = "" }, "valid staging observer server and environment IDs are required"},
		{"environment", func(p *Pins) { p.EnvironmentID = " staging" }, "valid staging observer server and environment IDs are required"},
		{"adapter", func(p *Pins) { p.HostingAdapterID = "UPPER" }, "distinct valid staging observer adapter IDs are required"},
		{"same adapter", func(p *Pins) { p.GameAdapterID = p.ExecutionAdapterID }, "distinct valid staging observer adapter IDs are required"},
		{"host", func(p *Pins) { p.InstanceID = "../410" }, "staging observer instance ID must be a Proxmox node and VM ID"},
		{"vm", func(p *Pins) { p.InstanceID = "pve/099" }, "staging observer instance ID must be a Proxmox node and VM ID"},
		{"leading zeros", func(p *Pins) { p.InstanceID = "pve/0410" }, "staging observer instance ID must be a Proxmox node and VM ID"},
		{"unit", func(p *Pins) { p.UnitID = "bad.socket" }, "valid staging observer service unit ID is required"},
		{"release", func(p *Pins) { p.ReleaseID = "release\x00id" }, "valid staging observer release ID is required"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pins := testPins()
			test.change(&pins)
			implementation, err := NewSystemd(supportedProtocol, pins, func(context.Context) error { return nil })
			assertConstructionError(t, implementation, err, test.want)
		})
	}
}

func assertConstructionError(t *testing.T, implementation adapter.Implementation, err error, want string) {
	t.Helper()
	if implementation != nil || err == nil || err.Error() != want {
		t.Fatalf("construction returned %v and %v, want nil and %q", implementation, err, want)
	}
}

func TestNewObserversRequireSupportedProtocolAndCallbacks(t *testing.T) {
	unit, err := NewSystemd("2.0.0", testPins(), func(context.Context) error { return nil })
	assertConstructionError(t, unit, err, "unsupported staging observer protocol version")
	unit, err = NewSystemd(supportedProtocol, testPins(), nil)
	assertConstructionError(t, unit, err, "staging systemd inspection callback is required")
	game, err := NewPaper(supportedProtocol, testPins(), map[string]string{"paper": testDigest}, nil)
	assertConstructionError(t, game, err, "staging Paper observation callback is required")
}

func TestNewPaperRequiresBoundedValidArtifactPins(t *testing.T) {
	const pinError = "staging Paper observation requires valid artifact IDs and SHA-256 digests"
	many := make(map[string]string)
	for index := range 257 {
		many[fmt.Sprintf("artifact-%d", index)] = testDigest
	}
	tests := []struct {
		name string
		pins map[string]string
		want string
	}{
		{"empty", nil, "staging Paper observation requires 1 to 256 pinned artifacts"},
		{"large", many, "staging Paper observation requires 1 to 256 pinned artifacts"},
		{"bad name", map[string]string{"": testDigest}, pinError},
		{"bad hash", map[string]string{"paper": "malformed"}, pinError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			game, err := NewPaper(supportedProtocol, testPins(), test.pins, func(context.Context) (map[string]string, error) {
				return nil, nil
			})
			assertConstructionError(t, game, err, test.want)
		})
	}
}

func TestPaperArtifactIDsMatchProtocolUnicodeLimit(t *testing.T) {
	const character = "\U0001F9F1"
	t.Run("160 characters accepted by the registry", func(t *testing.T) {
		artifactID := strings.Repeat(character, 160)
		digests := map[string]string{artifactID: testDigest}
		registry := loadObserverRegistry(t)
		game := requireObserver(t, func() (adapter.Implementation, error) {
			return NewPaper(registry.ProtocolVersion(), testPins(), digests, func(context.Context) (map[string]string, error) {
				return digests, nil
			})
		})
		registerObserver(t, registry, game, gameAction, "1")

		response, err := registry.Invoke(t.Context(), testPins().GameAdapterID, requestFor(gameAction, testGameInput()))
		if err != nil {
			t.Fatal(err)
		}
		if response.Result.Outcome != adapter.OutcomeCompleted {
			t.Fatalf("outcome = %q, want completed", response.Result.Outcome)
		}
	})

	t.Run("161 characters refused during configuration", func(t *testing.T) {
		digests := map[string]string{strings.Repeat(character, 161): testDigest}
		game, err := NewPaper(supportedProtocol, testPins(), digests, func(context.Context) (map[string]string, error) {
			t.Fatal("overlong artifact ID reached the Paper callback")
			return nil, nil
		})
		assertConstructionError(t, game, err, "staging Paper observation requires valid artifact IDs and SHA-256 digests")
	})
}
