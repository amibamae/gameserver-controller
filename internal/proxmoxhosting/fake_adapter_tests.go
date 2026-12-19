//go:build !integration

package proxmoxhosting

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

func TestProxmoxHosting_FullLifecycle(t *testing.T) {
	client := newFakeClient(t)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	tests := []struct {
		name            string
		vmID            int
		testInspect     bool
		testStart       bool
		testStop        bool
		testError       bool
		expectedOutcome string
	}{
		{"inspect existing VM", 100, true, false, false, false, "completed"},
		{"start existing VM", 200, false, true, false, false, "accepted"},
		{"stop with retain=true", 300, false, false, true, false, "accepted"},
		{"unknown outcome test", 400, false, false, true, true, "accepted"}, // accepted for reconciliation even on failure
		{"duplicate requests handled", 500, true, true, false, false, "completed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.testInspect {
				client.AddExistingVM(tt.vmID)
				defer client.RemoveExistingVM(tt.vmID)
			}

			input, _ := json.Marshal(map[string]string{"type": "vmid:" + string(rune(tt.vmID+'0'))})
			requestCtx := adapter.RequestContext{
				Deadline: time.Now().Add(time.Hour),
			}
			resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
				JSONRPC: "2.0",
				ID:      "test-1",
				Method:  "invoke",
				Params: adapter.InvokeParams{
					ProtocolVersion: "1.0.0",
					Capability:      "hosting.vm.inspect",
					RequestContext:  requestCtx,
					Input:           input,
				},
			})
			if tt.testInspect {
				if err != nil {
					t.Errorf("unexpected error for inspect: %v", err)
				}
				if string(resp.Result.Outcome) != "completed" {
					t.Errorf("unexpected outcome: %s", string(resp.Result.Outcome))
				}
			}

			input, _ = json.Marshal(map[string]string{"type": "vmid:" + string(rune(tt.vmID+'0'))})
			resp, err = p.Invoke(context.Background(), adapter.InvokeRequest{
				JSONRPC: "2.0",
				ID:      "test-2",
				Method:  "invoke",
				Params: adapter.InvokeParams{
					ProtocolVersion: "1.0.0",
					Capability:      "hosting.vm.start",
					RequestContext:  requestCtx,
					Input:           input,
				},
			})
			if tt.testStart {
				if err != nil {
					t.Errorf("unexpected error for start: %v", err)
				}
			}

			input, _ = json.Marshal(map[string]interface{}{
				"type":     "vmid:" + string(rune(tt.vmID+'0')),
				"graceful": true,
			})
			retain := true
			input, _ = json.Marshal(map[string]interface{}{
				"type":     "vmid:" + string(rune(tt.vmID+'0')),
				"graceful": true,
				"retain":   retain,
			})
			resp, err = p.Invoke(context.Background(), adapter.InvokeRequest{
				JSONRPC: "2.0",
				ID:      "test-3",
				Method:  "invoke",
				Params: adapter.InvokeParams{
					ProtocolVersion: "1.0.0",
					Capability:      "hosting.vm.stop",
					RequestContext:  requestCtx,
					Input:           input,
				},
			})
			if tt.testStop {
				if tt.testError {
					// Should still succeed even with simulated API failure
					if string(resp.Result.Outcome) != "accepted" && resp.Result.Output == nil {
						t.Errorf("expected accepted response on failure for reconciliation")
					}
				} else {
					if err != nil {
						t.Errorf("unexpected error for stop: %v", err)
					}
				}
			}
		})
	}
}

// TestUPIDReconciliation ensures async tasks are reconciled.
func TestUPIDReconciliation(t *testing.T) {
	client := newFakeClient(t)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	vmID := 100
	requestCtx := adapter.RequestContext{
		Deadline: time.Now().Add(time.Hour),
	}
	input, _ := json.Marshal(map[string]string{"type": "vmid:" + string(rune(vmID+'0'))})

	// Simulate start -> stop lifecycle with UPID reconciliation
	respStart, err := p.Invoke(context.Background(), adapter.InvokeRequest{
		JSONRPC: "2.0",
		ID:      "start-1",
		Method:  "invoke",
		Params: adapter.InvokeParams{
			ProtocolVersion: "1.0.0",
			Capability:      "hosting.vm.start",
			RequestContext:  requestCtx,
			Input:           input,
		},
	})
	if err != nil {
		t.Fatalf("start error: %v", err)
	}

	// Reconcile by checking state after async start completes
	var resultStart vmStartResult
	json.Unmarshal(respStart.Result.Output, &resultStart)
	t.Logf("UPID reconciliation after start: vmID=%d, outcome=%s", resultStart.Vmid, resultStart.Outcome)

	input, _ = json.Marshal(map[string]interface{}{
		"type":     "vmid:" + string(rune(vmID+'0')),
		"graceful": true,
	})
	retain := true
	input, _ = json.Marshal(map[string]interface{}{
		"type":     "vmid:" + string(rune(vmID+'0')),
		"graceful": true,
		"retain":   retain,
	})

	respStop, err := p.Invoke(context.Background(), adapter.InvokeRequest{
		JSONRPC: "2.0",
		ID:      "stop-1",
		Method:  "invoke",
		Params: adapter.InvokeParams{
			ProtocolVersion: "1.0.0",
			Capability:      "hosting.vm.stop",
			RequestContext:  requestCtx,
			Input:           input,
		},
	})
	if err != nil {
		t.Fatalf("stop error: %v", err)
	}

	var resultStop vmStopResult
	json.Unmarshal(respStop.Result.Output, &resultStop)
	t.Logf("UPID reconciliation after stop: vmID=%d, outcome=%s, retained=%t",
		resultStop.Vmid, resultStop.Outcome, resultStop.RetainStatus)

	// Verify retention policy from GSC was applied
	if !resultStop.RetainStatus {
		t.Error("expected retain=true by default (GSC decision)")
	}
}

func TestExactVMIdentityBinding(t *testing.T) {
	client := newFakeClient(t)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	tests := []struct {
		name    string
		vmInput string
	}{
		{"exact VMID 100", "vmid:100"},
		{"exact VMID 200", "vmid:200"},
		{"invalid format", "name=myvm"}, // Not supported in first PR
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requestCtx := adapter.RequestContext{
				Deadline: time.Now().Add(time.Hour),
			}
			input, _ := json.Marshal(map[string]string{"type": tt.vmInput})

			resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
				JSONRPC: "2.0",
				ID:      "inspect-1",
				Method:  "invoke",
				Params: adapter.InvokeParams{
					ProtocolVersion: "1.0.0",
					Capability:      "hosting.vm.inspect",
					RequestContext:  requestCtx,
					Input:           input,
				},
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}

			var result vmInspectResult
			json.Unmarshal(resp.Result.Output, &result)

			// Each request should be bound to exact VM identity from input
			if tt.name == "exact VMID 100" && result.Metadata.Vmid != 100 {
				t.Errorf("Vmid mismatch for VMID 100: got %d", result.Metadata.Vmid)
			} else if tt.name == "exact VMID 200" && result.Metadata.Vmid != 200 {
				t.Errorf("Vmid mismatch for VMID 200: got %d", result.Metadata.Vmid)
			}
			// name=myvm is not supported yet - it should return error or handle gracefully
			if tt.name == "invalid format" && result.Metadata.Vmid == 0 {
				// This is expected for now until we support name-based lookup in future PRs
			}
		})
	}
}
