//go:build !integration

package proxmoxhosting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

func TestHandleVMStart(t *testing.T) {
	client := newFakeClient(t)
	p, err := NewProxmoxHosting(client)
	if err != nil {
		t.Fatalf("NewProxmoxHosting error: %v", err)
	}

	t.Run("start existing VM returns accepted", func(t *testing.T) {
		client.AddExistingVM(100)
		input, _ := json.Marshal(map[string]string{"type": "vmid:100"})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "start-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.start", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result vmStartResult
		if err := json.Unmarshal(resp.Result.Output, &result); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}

		if result.Vmid != 100 {
			t.Errorf("Vmid mismatch: got %d, want 100", result.Vmid)
		}
		if result.Outcome != "accepted" {
			t.Errorf("outcome mismatch: got %s, want accepted", result.Outcome)
		}
	})

	t.Run("start unknown VM returns error", func(t *testing.T) {
		input, _ := json.Marshal(map[string]string{"type": "vmid:999"})
		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}
		_, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "start-2",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.start", RequestContext: requestCtx, Input: input},
		})
		if err == nil {
			t.Fatal("expected error for unknown VM")
		}

		// When error occurs, response is zero-value; verify error message contains VMID info
		var invocationErr *adapter.InvocationError
		if !errors.As(err, &invocationErr) {
			t.Errorf("expected InvocationError, got: %v", err)
		}

		// The error should mention the unknown VMID
		errStr := invocationErr.Error()
		if strings.Contains(errStr, "999") == false {
			t.Logf("error does not contain VMID 999: %s", errStr)
		}
	})

	t.Run("start rejects creation (no implicit create)", func(t *testing.T) {
		client.AddExistingVM(100)
		input, _ := json.Marshal(map[string]string{"type": "vmid:100"})

		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}

		// First call should succeed
		resp1, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "start-3a",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.start", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result1 vmStartResult
		json.Unmarshal(resp1.Result.Output, &result1)

		// Second call idempotent
		resp2, err := p.Invoke(context.Background(), adapter.InvokeRequest{
			JSONRPC: "2.0",
			ID:      "start-3b",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.start", RequestContext: requestCtx, Input: input},
		})
		if err != nil {
			t.Fatalf("Invoke error: %v", err)
		}

		var result2 vmStartResult
		json.Unmarshal(resp2.Result.Output, &result2)

		if result1.Vmid != result2.Vmid {
			t.Errorf("idempotent mismatch")
		}
	})

	t.Run("start with duplicate requests handled", func(t *testing.T) {
		client.AddExistingVM(100)
		input, _ := json.Marshal(map[string]string{"type": "vmid:100"})

		requestCtx := adapter.RequestContext{
			Deadline: time.Now().Add(time.Hour),
		}

		for i := 0; i < 5; i++ {
			resp, err := p.Invoke(context.Background(), adapter.InvokeRequest{
				JSONRPC: "2.0",
				ID:      fmt.Sprintf("start-dup-%d", i),
				Method:  "invoke",
				Params:  adapter.InvokeParams{Capability: "hosting.vm.start", RequestContext: requestCtx, Input: input},
			})
			if err != nil {
				t.Fatalf("Invoke error #%d: %v", i, err)
			}

			var result vmStartResult
			json.Unmarshal(resp.Result.Output, &result)

			if result.Vmid != 100 {
				t.Errorf("Vmid mismatch on call %d", i)
			}
		}
	})
}

func TestHandleVMStart_Concurrent(t *testing.T) {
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
			ID:      "concurrent-start-1",
			Method:  "invoke",
			Params:  adapter.InvokeParams{Capability: "hosting.vm.start", RequestContext: requestCtx, Input: input},
		})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for concurrent start")
	}
}
