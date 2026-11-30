// Package paper provides tests for the Paper game adapter implementation.
package paper

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// InvokeRequest and InvokeParams are copied here to avoid circular imports.
type InvokeRequest = adapter.InvokeRequest
type InvokeParams = adapter.InvokeParams

func TestPaperAdapterDescriptor(t *testing.T) {
	desc := Descriptor()
	if desc.AdapterID != "paper" {
		t.Errorf("expected adapter ID paper, got %s", desc.AdapterID)
	}
	if desc.Category != "game" {
		t.Errorf("expected category game, got %s", desc.Category)
	}
	if len(desc.Capabilities) == 0 {
		t.Error("expected capabilities to be advertised")
	}
	t.Logf("adapter descriptor: %+v", desc)
}

func TestPaperAdapterDescribe(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	input, _ := json.Marshal(map[string]string{"release": "1.20.4"})
	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-1",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityDescribe, Input: input,
		},
	})
	if err != nil {
		t.Fatalf("invoke describe failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if result["game"] != "minecraft" {
		t.Errorf("expected game minecraft, got %s", result["game"])
	}
	t.Logf("describe result: %+v", result)
}

func TestPaperAdapterInstall(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	input, _ := json.Marshal(map[string]string{"release": "1.20.4"})
	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-2",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityInstall, Input: input,
		},
	})
	if err != nil {
		t.Fatalf("invoke install failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if result["outcome"] != "installed" {
		t.Errorf("expected outcome installed, got %s", result["outcome"])
	}
	t.Logf("install result: %+v", result)
}

func TestPaperAdapterConfigure(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	input, _ := json.Marshal(map[string]string{"config": "/world/config"})
	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-3",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityConfigure, Input: input,
		},
	})
	if err != nil {
		t.Fatalf("invoke configure failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if result["outcome"] != "configured" {
		t.Errorf("expected outcome configured, got %s", result["outcome"])
	}
	t.Logf("configure result: %+v", result)
}

func TestPaperAdapterValidateInstallation(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-4",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityValidate, Input: nil,
		},
	})
	if err != nil {
		t.Fatalf("invoke validate failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if !result["valid"].(bool) {
		t.Error("expected validation to be valid")
	}
	t.Logf("validate result: %+v", result)
}

func TestPaperAdapterReadinessCheck(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	input, _ := json.Marshal(map[string]string{"checks": "process-port"})
	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-5",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityReadiness, Input: input,
		},
	})
	if err != nil {
		t.Fatalf("invoke readiness check failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if !result["ready"].(bool) {
		t.Error("expected readiness to be true")
	}
	t.Logf("readiness check result: %+v", result)
}

func TestPaperAdapterHealthCheck(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-6",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityHealth, Input: nil,
		},
	})
	if err != nil {
		t.Fatalf("invoke health check failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if result["result"] != "ok" {
		t.Errorf("expected health result ok, got %s", result["result"])
	}
	t.Logf("health check result: %+v", result)
}

func TestPaperAdapterSaveRequest(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	input, _ := json.Marshal(map[string]string{"force": "false"})
	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-7",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilitySave, Input: input,
		},
	})
	if err != nil {
		t.Fatalf("invoke save request failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if !result["confirmed"].(bool) {
		t.Error("expected save request to be confirmed")
	}
	t.Logf("save request result: %+v", result)
}

func TestPaperAdapterDataDescribe(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-8",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityData, Input: nil,
		},
	})
	if err != nil {
		t.Fatalf("invoke data describe failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	dataSetsRaw := result["data_sets"]
	var dataSets []map[string]any
	switch v := dataSetsRaw.(type) {
	case []map[string]any:
		dataSets = v
	case []interface{}:
		// Convert from []interface{} to []map[string]any for testing
		dataSets = make([]map[string]any, len(v))
		for i, item := range v {
			if m, ok := item.(map[string]any); ok {
				dataSets[i] = m
			}
		}
	default:
		t.Errorf("unexpected data_sets type: %T", dataSetsRaw)
	}

	if len(dataSets) == 0 {
		t.Error("expected at least one data set")
	}
	t.Logf("data describe result: %+v", result)
}

func TestPaperAdapterBackupPrepare(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	input, _ := json.Marshal(map[string]string{"consistency_mode": "offline"})
	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-9",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityBackupPrep, Input: input,
		},
	})
	if err != nil {
		t.Fatalf("invoke backup prepare failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if !result["prepared"].(bool) {
		t.Error("expected backup to be prepared")
	}
	t.Logf("backup prepare result: %+v", result)
}

func TestPaperAdapterCompatibilityCheck(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	input, _ := json.Marshal(map[string]string{"source_release": "1.20.4", "target_release": "1.20.4"})
	resp, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-10",
		Method:  "",
		Params: InvokeParams{
			Capability: capabilityCompat, Input: input,
		},
	})
	if err != nil {
		t.Fatalf("invoke compatibility check failed: %v", err)
	}

	result := map[string]any{}
	if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
		t.Fatalf("could not unmarshal response: %v", err)
	}

	if result["status"] != "compatible" {
		t.Errorf("expected compatible status, got %s", result["status"])
	}
	t.Logf("compatibility check result: %+v", result)
}

func TestPaperAdapterUnsupportedCapability(t *testing.T) {
	config := Config{
		AdapterID:     "paper",
		EnvironmentID: "test-env",
		ServerName:    "test-server-1",
	}
	adapter := New(config)

	_, err := adapter.Invoke(context.Background(), InvokeRequest{
		JSONRPC: "2.0",
		ID:      "test-error",
		Method:  "",
		Params: InvokeParams{
			Capability: "unsupported.capability", Input: nil,
		},
	})
	if err == nil {
		t.Error("expected error for unsupported capability")
	}
	t.Logf("error: %v", err)
}
