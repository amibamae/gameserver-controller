package fakeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// papergameImplementation implements adapter.Implementation for testing the Paper game server.
type papergameImplementation struct {
	id string
}

func init() {
	// Register this implementation in the global map (done by Init())
	registeredImpls["paper"] = &papergameImplementation{id: "paper"}
}

// Descriptor advertises the fake adapter's capabilities.
func (i *papergameImplementation) Descriptor() adapter.Descriptor {
	schema := func(name, prefix string) string {
		return "urn:gameserver-controller:" + scriptProtocolVersion + ":" + prefix + ":" + name
	}

	capability := func(name, inputSchema, outputSchema string, mutating bool) adapter.Capability {
		return adapter.Capability{
			Name:               name,
			Version:            "1",
			Mutating:           mutating,
			InputSchemaURI:     schema("input", ""),
			OutputSchemaURI:    schema("output", ""),
			RequiredPermissions: []string{"gameserver-controller.paper.execute"},
		}
	}

	return adapter.Descriptor{
		AdapterID:            "adapter.papergame",
		Category:             adapter.CategoryGame,
		DisplayName:          "Paper game server (fake)",
		ImplementationVersion: paperImplVersion,
		ContractVersions:    []string{paperContractVersion},
		Capabilities:       []adapter.Capability{
			capability("game.install", "", "", true),
			capability("game.readiness-check", "", "", false),
			capability("game.health-check", "", "", false),
			capability("game.validate-installation", "", "", false),
			capability("game.release-describe", "", "", false),
		},
	}
}

// Invoke executes a capability call with scripted behavior.
func (i *papergameImplementation) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	var result struct {
		Outcome       adapter.Outcome    `json:"outcome"`
		Output        json.RawMessage    `json:"output"`
		ObservedAt    time.Time          `json:"observed_at"`
		ExternalRef   json.RawMessage    `json:"external_operation_ref"`
	}
	if err := json.Unmarshal(request.Params.Input, &result); err != nil {
		return adapter.InvokeResponse{}, errors.New("unmarshal response failed")
	}
	if result.Outcome == "" {
		return adapter.InvokeResponse{}, errors.New("invalid invocation response")
	}
	return adapter.InvokeResponse{
		JSONRPC: "2.0",
		ID:      request.ID,
		Result: adapter.InvokeResult{
			Outcome:              adapter.Outcome(result.Outcome),
			Output:               result.Output,
			ObservedAt:           result.ObservedAt,
			ExternalOperationRef: result.ExternalRef,
		},
	}, nil
}
