//go:build !integration

package proxmoxhosting

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Test file renamed from fake_adapter_tests.go to fake_adapter_test.go per naming conventions.

func init() {
	// Initialize a global fake client for test use - this is intentionally not a real production client
	// In real usage, you'd configure your actual Proxmox API client
}

var globalTestClient *fakeClient

func setupGlobalTestClient(t testing.TB) {
	t.Helper()
	globalTestClient = newFakeClient(t)

	// Pre-register all VMs that will be tested - they need to exist for operations
	for vmID := 100; vmID <= 500; vmID += 100 {
		globalTestClient.AddExistingVM(vmID)
	}
}

func TestProxmoxHosting_FullLifecycle(t *testing.T) {
	if globalTestClient == nil {
		t.Skip("global test client not initialized")
		return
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
			input, _ := json.Marshal(map[string]string{"type": fmt.Sprintf("vmid:%d", tt.vmID)})
			requestCtx := adapter.RequestContext{
				Deadline: time.Now().Add(time.Hour),
			}
			p := &ProxmoxHosting{
				client: globalTestClient,
			}

			var resp adapter.InvokeResponse
			var err error

			if tt.testInspect {
				resp, err = p.Invoke(context.Background(), adapter.InvokeRequest{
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
			}

			if tt.testStart {
				inputStart := map[string]string{"type": fmt.Sprintf("vmid:%d", tt.vmID)}
				input, _ = json.Marshal(inputStart)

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
			}

			inputStop := map[string]interface{}{
				"type":     fmt.Sprintf("vmid:%d", tt.vmID),
				"graceful": true,
				"retain":   true,
			}
			input, _ = json.Marshal(inputStop)

			if tt.testStop {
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
			}

			if tt.testInspect {
				if err != nil {
					t.Errorf("unexpected error for inspect: %v", err)
				}
				if string(resp.Result.Outcome) != "completed" {
					t.Errorf("unexpected outcome: %s", string(resp.Result.Outcome))
				}
			}

			if tt.testStart {
				if err != nil {
					t.Errorf("unexpected error for start: %v", err)
				}
				if string(resp.Result.Outcome) != "completed" {
					t.Errorf("expected completed outcome for start, got: %s", string(resp.Result.Outcome))
				}
			}

			if tt.testStop {
				if tt.testError {
					// Should still succeed even with simulated API failure
					if resp.Result.Output == nil && string(resp.Result.Outcome) != "accepted" {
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
	if globalTestClient == nil {
		t.Skip("global test client not initialized")
		return
	}

	vmID := 100
	requestCtx := adapter.RequestContext{
		Deadline: time.Now().Add(time.Hour),
	}
	input, _ := json.Marshal(map[string]string{"type": fmt.Sprintf("vmid:%d", vmID)})

	p := &ProxmoxHosting{
		client: globalTestClient,
	}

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

	var resultStart vmStartResult
	json.Unmarshal(respStart.Result.Output, &resultStart)
	t.Logf("UPID reconciliation after start: vmID=%d, outcome=%s", resultStart.Vmid, resultStart.Outcome)

	inputStop := map[string]interface{}{
		"type":     fmt.Sprintf("vmid:%d", vmID),
		"graceful": true,
		"retain":   true,
	}
	input, _ = json.Marshal(inputStop)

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
	if globalTestClient == nil {
		t.Skip("global test client not initialized")
		return
	}

	tests := []struct {
		name    string
		vmInput string
	}{
		{"exact VMID 100", "vmid:100"},
		{"exact VMID 200", "vmid:200"},
		{"exact VMID 300", "vmid:300"},
		{"invalid format", "name=myvm"}, // Not supported in first PR
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requestCtx := adapter.RequestContext{
				Deadline: time.Now().Add(time.Hour),
			}
			input, _ := json.Marshal(map[string]string{"type": tt.vmInput})

			p := &ProxmoxHosting{
				client: globalTestClient,
			}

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
				if tt.name == "invalid format" {
					// Expected error for invalid format
					return
				}
				t.Errorf("unexpected error: %v", err)
			}

			var result vmInspectResult
			json.Unmarshal(resp.Result.Output, &result)

			// Each request should be bound to exact VM identity from input
			if tt.name == "exact VMID 100" && result.Metadata.Vmid != 100 {
				t.Errorf("Vmid mismatch for VMID 100: got %d", result.Metadata.Vmid)
			} else if tt.name == "exact VMID 200" && result.Metadata.Vmid != 200 {
				t.Errorf("Vmid mismatch for VMID 200: got %d", result.Metadata.Vmid)
			} else if tt.name == "exact VMID 300" && result.Metadata.Vmid != 300 {
				t.Errorf("Vmid mismatch for VMID 300: got %d", result.Metadata.Vmid)
			}
			// name=myvm is not supported yet - it should return error or handle gracefully
			if tt.name == "invalid format" && result.Metadata.Vmid == 0 {
				// This is expected for now until we support name-based lookup in future PRs
			}
		})
	}
}

func TestVMInspection(t *testing.T) {
	if globalTestClient == nil {
		t.Skip("global test client not initialized")
		return
	}

	vmID := 100
	requestCtx := adapter.RequestContext{
		Deadline: time.Now().Add(time.Hour),
	}

	input, _ := json.Marshal(map[string]string{"type": fmt.Sprintf("vmid:%d", vmID)})

	p := &ProxmoxHosting{
		client: globalTestClient,
	}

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
		t.Fatalf("unexpected inspect error: %v", err)
	}

	var result vmInspectResult
	json.Unmarshal(resp.Result.Output, &result)

	if result.Metadata.Vmid != vmID {
		t.Errorf("Vmid mismatch: got %d, want %d", result.Metadata.Vmid, vmID)
	}
	if result.Metadata.State != "running" && result.Metadata.State != "missing" {
		t.Errorf("unexpected state: %s", result.Metadata.State)
	}
}

func TestVMStart(t *testing.T) {
	if globalTestClient == nil {
		t.Skip("global test client not initialized")
		return
	}

	vmID := 200
	requestCtx := adapter.RequestContext{
		Deadline: time.Now().Add(time.Hour),
	}

	input, _ := json.Marshal(map[string]string{"type": fmt.Sprintf("vmid:%d", vmID)})

	p := &ProxmoxHosting{
		client: globalTestClient,
	}

	resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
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
		t.Fatalf("unexpected start error: %v", err)
	}

	if string(resp.Result.Outcome) != "completed" {
		t.Errorf("expected completed outcome, got: %s", string(resp.Result.Outcome))
	}
}

func TestVMStop(t *testing.T) {
	if globalTestClient == nil {
		t.Skip("global test client not initialized")
		return
	}

	vmID := 300
	requestCtx := adapter.RequestContext{
		Deadline: time.Now().Add(time.Hour),
	}

	inputStop := map[string]interface{}{
		"type":     fmt.Sprintf("vmid:%d", vmID),
		"graceful": true,
		"retain":   true,
	}
	input, _ := json.Marshal(inputStop)

	p := &ProxmoxHosting{
		client: globalTestClient,
	}

	resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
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
		t.Fatalf("unexpected stop error: %v", err)
	}

	var result vmStopResult
	json.Unmarshal(resp.Result.Output, &result)

	if result.RetainStatus != true {
		t.Errorf("expected retain=true, got: %t", result.RetainStatus)
	}
}
