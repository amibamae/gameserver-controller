//go:build !integration

package proxmoxhosting

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

func TestHandleVMStop(t *testing.T) {
	client := newFakeClient(t)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	t.Run("stop with explicit retain=true", func(t *testing.T) {
		retain := true
		input, _ := json.Marshal(map[string]interface{}{
			"type":     "vmid:100",
			"graceful": true,
			"retain":   retain,
		})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "stop-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.stop", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmStopResult
		if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if result.Vmid != 100 {
			t.Errorf("Vmid mismatch: got %d, want 100", result.Vmid)
		}
		if result.Outcome != "accepted" {
			t.Errorf("outcome mismatch: got %s, want accepted", result.Outcome)
		}
		if !result.RetainStatus {
			t.Error("expected retain status to be true")
		}
	})

	t.Run("stop with explicit retain=false", func(t *testing.T) {
		retain := false
		input, _ := json.Marshal(map[string]interface{}{
			"type":     "vmid:100",
			"graceful": true,
			"retain":   retain,
		})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "stop-2",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.stop", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmStopResult
		if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if result.Vmid != 100 {
			t.Errorf("Vmid mismatch: got %d, want 100", result.Vmid)
		}
		if result.RetainStatus != false {
			t.Error("expected retain status to be false")
		}
	})

	t.Run("stop with nil retain uses GSC default", func(t *testing.T) {
		input, _ := json.Marshal(map[string]interface{}{
			"type":     "vmid:100",
			"graceful": true,
		})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "stop-3",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.stop", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmStopResult
		if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if result.Vmid != 100 {
			t.Errorf("Vmid mismatch: got %d, want 100", result.Vmid)
		}
		// GSC decides retention policy - defaults to true per protocol 1.0.0
		if !result.RetainStatus {
			t.Error("expected retain status to be true by default (GSC decision)")
		}
	})

	t.Run("stop invalid vmid returns error", func(t *testing.T) {
		input, _ := json.Marshal(map[string]interface{}{
			"type": "invalid",
		})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		_, err = p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "stop-invalid-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.stop", RequestContext: requestCtx, Input: input},
		})
		if err == nil {
			t.Error("expected error for invalid vmid")
		}
	})

	t.Run("stop empty vmid returns error", func(t *testing.T) {
		input, _ := json.Marshal(map[string]interface{}{
			"type":     "",
			"graceful": true,
		})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		_, err = p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "stop-empty-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.stop", RequestContext: requestCtx, Input: input},
		})
		if err == nil {
			t.Error("expected error for empty vmid")
		}
	})

	t.Run("stop unknown outcome is handled", func(t *testing.T) {
		retain := true
		input, _ := json.Marshal(map[string]interface{}{
			"type":     "vmid:100",
			"graceful": false, // force immediate stop that might fail
			"retain":   retain,
		})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "stop-unknown-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.stop", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmStopResult
		json.Unmarshal(resp.Result.Output, &result)

		// Should still return accepted for reconciliation even if stop fails
		if result.Outcome != "accepted" && result.Outcome != "outcome_unknown" {
			t.Errorf("unexpected outcome: %s", result.Outcome)
		}
	})
}

func TestVMStopResult_StoppedAt(t *testing.T) {
	now := time.Now()
	result := &vmStopResult{
		Vmid:         100,
		Outcome:      "completed",
		RetainStatus: true,
		StoppedAt:    &now,
	}

	output, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	var gotResult vmStopResult
	if err := json.Unmarshal(output, &gotResult); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	if gotResult.StoppedAt == nil {
		t.Error("expected stopped_at to be set")
	}
}

func TestVMStopResult_NoStoppedAt(t *testing.T) {
	result := &vmStopResult{
		Vmid:         100,
		Outcome:      "accepted",
		RetainStatus: true,
		StoppedAt:    nil, // Will be set after reconciliation
	}

	output, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	var gotResult vmStopResult
	if err := json.Unmarshal(output, &gotResult); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	// Initial response should have nil stopped_at
	if gotResult.StoppedAt != nil {
		t.Error("expected stopped_at to be nil initially")
	}
}

func TestVMStopResult_TimeRoundtrip(t *testing.T) {
	now := time.Now()
	result := &vmStopResult{
		Vmid:         100,
		Outcome:      "completed",
		RetainStatus: true,
		StoppedAt:    &now,
	}

	output, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	var gotResult vmStopResult
	if err := json.Unmarshal(output, &gotResult); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	if gotResult.StoppedAt == nil {
		t.Error("expected stopped_at to be set after roundtrip")
	}
}

func TestHandleVMStop_Concurrent(t *testing.T) {
	client := newFakeClient(t)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	ctx := context.Background()

	done := make(chan struct{})
	go func() {
		retain := true
		input, _ := json.Marshal(map[string]interface{}{
			"type":     "vmid:100",
			"graceful": true,
			"retain":   retain,
		})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		_, _ = p.Invoke(ctx, adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "concurrent-stop-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.stop", RequestContext: requestCtx, Input: input},
		})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for concurrent stop")
	}
}
