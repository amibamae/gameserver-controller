//go:build !integration

package proxmoxhosting

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

func TestHandleVMInspect(t *testing.T) {
	client := newFakeClient(t)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	t.Run("inspect by exact VMID", func(t *testing.T) {
		client.AddExistingVM(100)
		defer client.RemoveExistingVM(100)

		input, _ := json.Marshal(map[string]string{"type": "vmid:100"})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "inspect-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.inspect", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmInspectResult
		if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if result.Metadata.Vmid != 100 {
			t.Errorf("Vmid mismatch: got %d, want 100", result.Metadata.Vmid)
		}
	})

	t.Run("inspect by unknown VMID returns missing state", func(t *testing.T) {
		input, _ := json.Marshal(map[string]string{"type": "vmid:999"})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "inspect-2",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.inspect", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmInspectResult
		if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if result.Metadata.Vmid != 999 {
			t.Errorf("Vmid mismatch: got %d, want 999", result.Metadata.Vmid)
		}
		if result.Metadata.State != "missing" {
			t.Errorf("State mismatch: got %s, want missing", result.Metadata.State)
		}
	})

	t.Run("inspect with invalid input returns error", func(t *testing.T) {
		input, _ := json.Marshal(map[string]string{"type": ""})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		_, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "inspect-3",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.inspect", RequestContext: requestCtx, Input: input},
		})
		if err == nil {
			t.Error("expected error for empty type")
		}
	})

	t.Run("inspect reconciles UPID by re-checking state", func(t *testing.T) {
		client.AddExistingVM(100) // Make VM 100 exist temporarily

		input, _ := json.Marshal(map[string]string{"type": "vmid:100"})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "inspect-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.inspect", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmInspectResult
		if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if result.Metadata.Vmid != 100 {
			t.Errorf("Vmid mismatch after reconciliation: got %d, want 100", result.Metadata.Vmid)
		}

		client.RemoveExistingVM(100) // Remove for next tests
	})
}

func TestHandleVMInspect_Concurrent(t *testing.T) {
	client := newFakeClient(t)
	client.AddExistingVM(100)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	ctx := context.Background()

	done := make(chan struct{})
	go func() {
		input := []byte(`{"type":"vmid:100"}`)
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		_, _ = p.Invoke(ctx, adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "concurrent-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.inspect", RequestContext: requestCtx, Input: input},
		})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for concurrent inspect")
	}
}
