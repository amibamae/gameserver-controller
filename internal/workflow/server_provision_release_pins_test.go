package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/store"
)

// An install result that is internally consistent but does not match the
// trusted release pins must never let provisioning continue: unit creation
// and completion both refuse it.
func TestProvisionRefusesInstallOutsideTrustedReleasePins(t *testing.T) {
	other := map[string]any{"algorithm": "sha256", "digest": strings.Repeat("c", 64)}
	pinned := map[string]any{"algorithm": "sha256", "digest": strings.Repeat("a", 64)}
	result := func(id string, checksum map[string]any) map[string]any {
		return map[string]any{"artifact_id": id, "result": "verified", "expected_checksum": checksum, "observed_checksum": checksum}
	}
	cases := []struct {
		name    string
		results []any
	}{
		{"checksum the release does not pin", []any{result("server-jar", other)}},
		{"artifact the release does not pin", []any{result("other-jar", pinned)}},
		{"extra artifact", []any{result("server-jar", pinned), result("other-jar", pinned)}},
		{"same artifact twice", []any{result("server-jar", pinned), result("server-jar", pinned)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := provisionR3Complete(t, false)
			c.operation = provisionR3Clone(c.operation)
			provisionR3Output(provisionInstallStep, provisionR3Set("artifact_results", tc.results))(t, &c.operation)
			unit := c.operation.Steps[provisionR3StepIndex(t, c.operation, provisionCreateUnitStep)]
			const unitWant = "execution unit creation requires verified installation of the pinned game release"
			if got := provisionErrText(c.f.workflow.CheckPreconditions(context.Background(), c.operation, unit)); got != unitWant {
				t.Fatalf("CheckPreconditions(unit create) = %q, want %q", got, unitWant)
			}
			const completionWant = "server.provision installation does not match the trusted release pins"
			if got := provisionErrText(c.f.workflow.ValidateCompletion(context.Background(), c.operation)); got != completionWant {
				t.Fatalf("ValidateCompletion = %q, want %q", got, completionWant)
			}
		})
	}
}

// The unchanged fixture installs exactly the pinned artifact, so the same
// checks pass; this keeps the refusals above from passing for another reason.
func TestProvisionAcceptsInstallMatchingTrustedReleasePins(t *testing.T) {
	c := provisionR3Complete(t, false)
	unit := c.operation.Steps[provisionR3StepIndex(t, c.operation, provisionCreateUnitStep)]
	if err := c.f.workflow.CheckPreconditions(context.Background(), c.operation, unit); err != nil {
		t.Fatalf("CheckPreconditions(unit create) = %v, want nil", err)
	}
	if !provisionInstallPinned(c.operation, c.f.profile) {
		t.Fatal("install matching the trusted pins was not accepted")
	}
}

// Planning refuses a profile whose trusted release metadata is missing, is
// for another release, or pins no usable artifacts.
func TestProvisionPlanRequiresTrustedReleasePins(t *testing.T) {
	cases := []struct {
		name    string
		release json.RawMessage
		want    string
	}{
		{"missing", nil, "trusted target game release metadata failed schema validation"},
		{"other release", provisionR3MustEdit(provisionTestRelease(), "release_id", "paper-test-2"),
			"trusted target release metadata does not match the selected game adapter and release"},
		{"other game adapter", provisionR3MustEdit(provisionTestRelease(), "game_adapter_id", "game.other"),
			"trusted target release metadata does not match the selected game adapter and release"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newProvisionPlanFixture(t)
			profile := f.profile
			profile.GameReleaseDescription = tc.release
			provisionR3Rewire(t, &f, &staticProvisionProfileResolver{profile: profile})
			steps, err := f.workflow.BuildPlan(context.Background(), f.operation)
			if got := provisionErrText(err); got != tc.want || steps != nil {
				t.Fatalf("BuildPlan = %d steps, %q; want %q", len(steps), got, tc.want)
			}
		})
	}
}

func TestProvisionReleasePinsRejectIncompleteMetadata(t *testing.T) {
	cases := []struct {
		name, description, want string
	}{
		{"not JSON", `{`, "decode trusted release artifact pins: unexpected end of JSON input"},
		{"no artifacts", `{"artifacts":[]}`, "trusted release metadata pins no artifacts"},
		{"no artifact ID", `{"artifacts":[{"artifact_id":"","checksum":{"algorithm":"sha256"}}]}`, "trusted release metadata has an incomplete artifact pin"},
		{"no checksum", `{"artifacts":[{"artifact_id":"server-jar"}]}`, "trusted release metadata has an incomplete artifact pin"},
		{"duplicate", `{"artifacts":[{"artifact_id":"server-jar","checksum":{}},{"artifact_id":"server-jar","checksum":{}}]}`,
			`trusted release metadata pins artifact "server-jar" more than once`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pins, err := provisionReleasePins(json.RawMessage(tc.description))
			if got := provisionErrText(err); got != tc.want || pins != nil {
				t.Fatalf("provisionReleasePins = %v, %q; want %q", pins, got, tc.want)
			}
		})
	}
}

// provisionInstallPinned fails closed for unusable pins, an undecodable
// install output, or a different release.
func TestProvisionInstallPinnedFailsClosed(t *testing.T) {
	c := provisionR3Complete(t, false)
	broken := c.f.profile
	broken.GameReleaseDescription = json.RawMessage(`{"artifacts":[]}`)
	other := c.f.profile
	other.GameReleaseID = "paper-test-2"
	undecodable := provisionR3Clone(c.operation)
	undecodable.Steps[provisionR3StepIndex(t, undecodable, provisionInstallStep)].Output = json.RawMessage(`[]`)
	cases := []struct {
		name      string
		operation store.OperationRecord
		profile   ServerProvisionProfile
	}{
		{"unusable pins", c.operation, broken},
		{"other release", c.operation, other},
		{"undecodable install output", undecodable, c.f.profile},
	}
	for _, tc := range cases {
		if provisionInstallPinned(tc.operation, tc.profile) {
			t.Errorf("%s: install was accepted", tc.name)
		}
	}
}
