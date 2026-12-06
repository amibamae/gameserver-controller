package cloudflaredns

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Requirement (protocol/conformance/requirements.md, DNS): a direct_join
// upsert needs a current readiness assertion bound to the exact server,
// environment and instance; a record is usable only after a confirmed
// observation of exactly the requested values and TTL; A values are IPv4 and
// AAAA values IPv6. Vector:
// dns-record-upsert-purpose-readiness-and-confirmation.json.
//
// This test sends every request in the vector to the registered adapter (the
// registry validates input and output schemas) against a fake Cloudflare
// API. The vector's responses describe what an adapter might report; here the
// adapter itself must produce a response that the vector's expectations
// accept.

const (
	schemaRefusal      = `invalid input for capability "integration.dns.record.upsert": schema `
	outsideZoneRefusal = "DNS record target is outside this adapter's zone or environment"
	wrongFamilyRefusal = "DNS record values must be unique IP addresses matching the record type"
)

type upsertVectorCase struct {
	CaseID   string          `json:"case_id"`
	Request  json.RawMessage `json:"request"`
	Response struct {
		ReasonCode string `json:"reason_code"`
	} `json:"response"`
}

type upsertVectorExpectation struct {
	CaseID                string `json:"case_id"`
	RequestSchemaValid    bool   `json:"request_schema_valid"`
	EnvironmentConsistent bool   `json:"environment_consistent"`
	ChangePermitted       bool   `json:"change_permitted"`
}

func loadUpsertVector(t *testing.T) ([]upsertVectorCase, []upsertVectorExpectation) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "conformance", "test-vectors", "dns-record-upsert-purpose-readiness-and-confirmation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Input struct {
			Evaluations []upsertVectorCase `json:"evaluations"`
		} `json:"input"`
		Expected struct {
			Evaluations []upsertVectorExpectation `json:"evaluations"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	cases, expected := vector.Input.Evaluations, vector.Expected.Evaluations
	if len(cases) == 0 || len(cases) != len(expected) {
		t.Fatalf("vector has %d cases and %d expectations", len(cases), len(expected))
	}
	return cases, expected
}

// bindToHarnessZone replaces the vector's zone external ID with the harness
// zone's, keeping the zone's environment so the cross-environment case stays
// cross-environment.
func bindToHarnessZone(t *testing.T, h *harness, request json.RawMessage) (map[string]any, upsertInput) {
	t.Helper()
	var generic map[string]any
	if err := json.Unmarshal(request, &generic); err != nil {
		t.Fatal(err)
	}
	record := generic["record"].(map[string]any)
	record["zone_ref"].(map[string]any)["external_id"] = h.impl.ZoneRef().ExternalID
	encoded, err := json.Marshal(generic)
	if err != nil {
		t.Fatal(err)
	}
	var typed upsertInput
	if err := json.Unmarshal(encoded, &typed); err != nil {
		t.Fatal(err)
	}
	return generic, typed
}

func TestUpsertVectorRequestsThroughTheAdapter(t *testing.T) {
	cases, expected := loadUpsertVector(t)
	for i, vectorCase := range cases {
		want := expected[i]
		t.Run(vectorCase.CaseID, func(t *testing.T) {
			if want.CaseID != vectorCase.CaseID {
				t.Fatalf("expectation %d is for %q, want %q", i, want.CaseID, vectorCase.CaseID)
			}
			h := newHarness(t)
			request, typed := bindToHarnessZone(t, h, vectorCase.Request)
			response, output, err := h.invoke("integration.dns.record.upsert", request)
			switch {
			case !want.RequestSchemaValid:
				requireRefusedBeforeProvider(t, h, err, schemaRefusal)
			case !want.EnvironmentConsistent:
				requireRefusedBeforeProvider(t, h, err, outsideZoneRefusal)
			case !want.ChangePermitted:
				requireRejectedWithoutChange(t, h, output, err, vectorCase.Response.ReasonCode)
			default:
				requireConfirmedExactly(t, h, response, output, err, typed)
			}
		})
	}
}

// requireRefusedBeforeProvider checks that an invalid or cross-environment
// request fails the invocation with an error that starts with wantPrefix,
// and never reaches Cloudflare.
func requireRefusedBeforeProvider(t *testing.T, h *harness, err error, wantPrefix string) {
	t.Helper()
	if err == nil || !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("err = %v, want an error starting with %q", err, wantPrefix)
	}
	if h.fake.requests != 0 || len(h.fake.mutations) != 0 {
		t.Fatalf("refused request reached Cloudflare: %d requests, mutations %v", h.fake.requests, h.fake.mutations)
	}
}

func requireRejectedWithoutChange(t *testing.T, h *harness, output map[string]any, err error, reason string) {
	t.Helper()
	if err != nil {
		t.Fatalf("a schema-valid refused request failed the invocation: %v", err)
	}
	if output["request_outcome"] != "rejected" || output["reason_code"] != reason {
		t.Fatalf("outcome %v reason %v, want rejected %s", output["request_outcome"], output["reason_code"], reason)
	}
	if len(h.fake.mutations) != 0 {
		t.Fatalf("a refused request changed records: %v", h.fake.mutations)
	}
}

// requireConfirmedExactly checks that a permitted request is confirmed for
// the requested record with exactly the requested values and TTL, and that
// Cloudflare holds the same.
func requireConfirmedExactly(t *testing.T, h *harness, response adapter.InvokeResponse, output map[string]any, err error, request upsertInput) {
	t.Helper()
	if err != nil {
		t.Fatalf("a permitted request failed: %v", err)
	}
	expect(t, response, output, "confirmed", "present", adapter.OutcomeCompleted)
	var confirmed struct {
		Record     recordTarget `json:"record"`
		Values     []string     `json:"values"`
		TTLSeconds int          `json:"ttl_seconds"`
	}
	if err := json.Unmarshal(response.Result.Output, &confirmed); err != nil {
		t.Fatal(err)
	}
	if confirmed.Record != request.Record || !sameValues(confirmed.Values, request.Values) || confirmed.TTLSeconds != request.TTLSeconds {
		t.Fatalf("confirmed %+v %v ttl %d, want %+v %v ttl %d", confirmed.Record, confirmed.Values, confirmed.TTLSeconds, request.Record, request.Values, request.TTLSeconds)
	}
	stored := h.fake.values(request.Record.Name, request.Record.RecordType)
	if len(stored) != 1 || stored[0] != fmt.Sprintf("%s/%d/false", request.Values[0], request.TTLSeconds) {
		t.Fatalf("Cloudflare holds %v, want %v", stored, request.Values)
	}
}

// TestReadinessBindingRefusalsOnUpsert covers refusals the vector does not
// list: readiness for another environment, and an assertion whose validity
// window is empty. Each is rejected before any change.
func TestReadinessBindingRefusalsOnUpsert(t *testing.T) {
	cases := map[string]struct {
		mutate func(*upsertInput)
		reason string
	}{
		"readiness for another environment": {func(u *upsertInput) { u.ReadinessAssertion.EnvironmentID = "production" }, "readiness_assertion_mismatch"},
		"readiness instance in another environment": {func(u *upsertInput) {
			u.ReadinessAssertion.InstanceRef.EnvironmentID = "production"
		}, "readiness_assertion_mismatch"},
		"empty validity window": {func(u *upsertInput) { u.ReadinessAssertion.ExpiresAt = u.ReadinessAssertion.ObservedAt }, "readiness_assertion_invalid"},
		"request instance in another environment": {func(u *upsertInput) {
			u.InstanceRef.EnvironmentID = "production"
			u.ReadinessAssertion.InstanceRef.EnvironmentID = "production"
		}, "instance_outside_environment"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			input := h.joinUpsert(testNow.Add(time.Minute))
			test.mutate(&input)
			_, output := h.mustInvoke("integration.dns.record.upsert", input)
			requireRejectedWithoutChange(t, h, output, nil, test.reason)
		})
	}
}

// TestUpsertValuesMustMatchTheAddressFamily checks the A=IPv4 and AAAA=IPv6
// rule on upsert values, not only on configured fallbacks. The registry's
// schema check refuses them first; the adapter's own check refuses them when
// it is called without the registry.
func TestUpsertValuesMustMatchTheAddressFamily(t *testing.T) {
	cases := map[string]struct {
		recordType string
		value      string
	}{
		"IPv6 value in an A record":       {"A", "2001:db8::20"},
		"IPv4 value in an AAAA record":    {"AAAA", "203.0.113.20"},
		"IPv4-mapped IPv6 in an A record": {"A", "::ffff:203.0.113.20"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			input := h.backendUpsert(test.value)
			input.Record.RecordType = test.recordType
			_, _, err := h.invoke("integration.dns.record.upsert", input)
			requireRefusedBeforeProvider(t, h, err, schemaRefusal)

			_, err = h.impl.Invoke(context.Background(), h.request("integration.dns.record.upsert", input))
			requireRefusedBeforeProvider(t, h, err, wrongFamilyRefusal)
		})
	}
}
