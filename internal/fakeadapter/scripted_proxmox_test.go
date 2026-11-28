// Package fakeadapter provides scripted in-process adapters for controller
// tests. It performs no network, process, or provider calls.
//
// TEST HARNESS: for tests only. Production code must not import this package.
package fakeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// ProxmoxScriptedProxied is a test adapter that uses the real scripted.go infrastructure.
type ProxmoxScriptedProxied struct {
	descriptor Descriptor
	scripts     map[string][]Reply
	nextReply   map[string]int
}

func NewProxmoxScriptedProxied(descriptor Descriptor) *ProxmoxScriptedProxied {
	return &ProxmoxScriptedProxied{
		descriptor: descriptor,
		scripts:    make(map[string][]Reply),
		nextReply:  make(map[string]int),
	}
}

func (p *ProxmoxScriptedProxied) SetReply(signature string, replies []Reply) {
	p.scripts[signature] = replies
	p.nextReply[signature] = 0
}

func (p *ProxmoxScriptedProxied) GetReplies(signature string) ([]Reply, bool) {
	if replies, ok := p.scripts[signature]; ok {
		return replies, true
	}
	return nil, false
}

func (p *ProxmoxScriptedProxied) IncrementReply(signature string) {
	p.nextReply[signature]++
}

// TestVerifyType tests that the proxmox scripted adapter implements all required methods.
func TestVerifyType(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	_ = scripted.Inspect(context.Background(), InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	_ = scripted.Start(context.Background(), InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	_ = scripted.Stop(context.Background(), InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	_ = scripted.Reboot(context.Background(), InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	_ = scripted.Destroy(context.Background(), InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	
	result, _ := scripted.ListInstances(context.Background(), "")
	if len(result) == 0 {
		t.Error("ListInstances should return at least one instance")
	}

	_ = scripted.HealthCheck(context.Background())

	var networkInfo NetworkInfo
	_ = networkInfo
}

// TestVerifyInterface tests that all methods compile.
func TestVerifyInterface(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	result, _ := scripted.Inspect(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	if result == nil {
		t.Error("Inspect should return non-nil result")
	}

	_, _ = scripted.Start(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	_, _ = scripted.Stop(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	_, _ = scripted.Reboot(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	_, _ = scripted.Destroy(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})

	instances, _ := scripted.ListInstances(ctx, "")
	if len(instances) != 2 {
		t.Errorf("ListInstances returned %d instances, want 2", len(instances))
	}

	result2, _ := scripted.InspectNetwork(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	if result2 == nil {
		t.Error("InspectNetwork should return non-nil result")
	}

	result3 := scripted.HealthCheck(ctx)
	if result3 != Up {
		t.Errorf("HealthCheck returned %v, want Up", result3)
	}

	_ = scripted.Inspect(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
}

// TestInspectResponse tests inspect operation response.
func TestInspectResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	type InspectOutput struct {
		VmID     int    `json:"vmid"`
		Status   string `json:"status"`
		Memory   int    `json:"memory"`
		Cores    int    `json:"cores"`
		Name     string `json:"name,omitempty"`
	}

	var output InspectOutput
	output.VmID = 100
	output.Status = "running"
	output.Memory = 4096
	output.Cores = 2

	response := json.Marshal(output)

	scripted.SetReply("inspect_100", []Reply{
		{Outcome: Success, Output: response},
	})

	ctx := context.Background()
	result, _ := scripted.Inspect(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})

	if result == nil {
		t.Fatal("Inspect returned nil")
	}

	var output2 InspectOutput
	err := json.Unmarshal(result.Output, &output2)
	if err != nil {
		t.Errorf("Unmarshal error = %v", err)
		return
	}

	if output2.VmID != 100 || output2.Status != "running" || output2.Memory != 4096 || output2.Cores != 2 {
		t.Errorf("Inspect output mismatch: got %+v, want %+v", output2, output)
	}
}

// TestStartResponse tests start operation response.
func TestStartResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	var taskResult struct {
		Completed bool   `json:"completed"`
		State     string `json:"state"`
	}

	taskResult.Completed = true
	taskResult.State = "active"

	response := json.Marshal(taskResult)

	scripted.SetReply("start_100", []Reply{
		{Outcome: Success, Output: response},
	})

	ctx := context.Background()
	result, err := scripted.Start(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
	if err != nil {
		t.Errorf("Start error = %v", err)
		return
	}

	var taskResult2 struct {
		Completed bool   `json:"completed"`
		State     string `json:"state"`
	}
	err = json.Unmarshal(result.Output, &taskResult2)
	if err != nil {
		t.Errorf("Unmarshal error = %v", err)
		return
	}

	if !taskResult2.Completed || taskResult2.State != "active" {
		t.Errorf("TaskResult mismatch: got %+v", taskResult2)
	}
}

// TestStopResponse tests stop operation response.
func TestStopResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	var taskResult struct {
		Completed bool   `json:"completed"`
		State     string `json:"state"`
	}

	taskResult.Completed = true
	taskResult.State = "stopped"

	response := json.Marshal(taskResult)

	scripted.SetReply("stop_100", []Reply{
		{Outcome: Success, Output: response},
	})

	ctx := context.Background()
	result, _ := scripted.Stop(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})

	var taskResult2 struct {
		Completed bool   `json:"completed"`
		State     string `json:"state"`
	}
	json.Unmarshal(result.Output, &taskResult2)

	if !taskResult2.Completed || taskResult2.State != "stopped" {
		t.Errorf("TaskResult mismatch: got %+v", taskResult2)
	}
}

// TestRebootResponse tests reboot operation response.
func TestRebootResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	var taskResult struct {
		Completed bool   `json:"completed"`
		State     string `json:"state"`
	}

	taskResult.Completed = true
	taskResult.State = "active"

	response := json.Marshal(taskResult)

	scripted.SetReply("reboot_100", []Reply{
		{Outcome: Success, Output: response},
	})

	ctx := context.Background()
	result, _ := scripted.Reboot(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})

	var taskResult2 struct {
		Completed bool   `json:"completed"`
		State     string `json:"state"`
	}
	json.Unmarshal(result.Output, &taskResult2)

	if !taskResult2.Completed || taskResult2.State != "active" {
		t.Errorf("TaskResult mismatch: got %+v", taskResult2)
	}
}

// TestDestroyResponse tests destroy operation response.
func TestDestroyResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	type DestroyOutput struct {
		Completed bool   `json:"completed"`
		ObservedAt time.Time `json:"observed_at"`
	}

	var output DestroyOutput
	output.Completed = true

	response := json.Marshal(output)

	scripted.SetReply("destroy_100", []Reply{
		{Outcome: Success, Output: response},
	})

	ctx := context.Background()
	result, _ := scripted.Destroy(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})

	if result.Completed != true {
		t.Errorf("Destroy.Completed = %v, want true", result.Completed)
	}
}

// TestListInstancesResponse tests list operation response.
func TestListInstancesResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	type InstanceRef struct {
		AdapterID     string `json:"adapter_id"`
		EnvironmentID string `json:"environment_id"`
		ResourceKind  string `json:"resource_kind"`
		ExternalID    string `json:"external_id"`
	}

	var instances []InstanceRef
	instances = append(instances, InstanceRef{AdapterID: "proxmox", ExternalID: "100"})
	instances = append(instances, InstanceRef{AdapterID: "proxmox", ExternalID: "101"})

	response := json.Marshal(instances)

	scripted.SetReply("list_instances", []Reply{
		{Outcome: Success, Output: response},
	})

	ctx := context.Background()
	result, _ := scripted.ListInstances(ctx, "")

	var instances2 []InstanceRef
	err := json.Unmarshal(result.Output, &instances2)
	if err != nil {
		t.Errorf("Unmarshal error = %v", err)
		return
	}

	if len(instances2) != 2 {
		t.Errorf("ListInstances returned %d instances, want 2", len(instances2))
	}
}

// TestInspectNetworkResponse tests network inspection response.
func TestInspectNetworkResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	type NetworkInfo struct {
		IPv4 []string `json:"ipv4"`
		IPv6 []string `json:"ipv6"`
	}

	var networkInfo NetworkInfo
	networkInfo.IPv4 = append(networkInfo.IPv4, "192.168.1.100")
	networkInfo.IPv6 = append(networkInfo.IPv6, "2001:db8::1")

	response := json.Marshal(networkInfo)

	scripted.SetReply("inspect_network_100", []Reply{
		{Outcome: Success, Output: response},
	})

	ctx := context.Background()
	result, _ := scripted.InspectNetwork(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})

	if result == nil {
		t.Fatal("InspectNetwork returned nil")
	}

	if len(result.IPv4) != 1 || len(result.IPv6) != 1 {
		t.Errorf("Network info mismatch: got %+v", result)
	}
}

// TestHealthCheckResponse tests health check response.
func TestHealthCheckResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	ctx := context.Background()
	result := scripted.HealthCheck(ctx)

	if result != Up {
		t.Errorf("HealthCheck returned %v, want Up", result)
	}
}

// TestFailureResponse tests failure case.
func TestFailureResponse(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	type FailureOutput struct {
		Completed bool   `json:"completed"`
		Error     string `json:"error,omitempty"`
	}

	var output FailureOutput
	output.Completed = false
	output.Error = "instance in use"

	response := json.Marshal(output)

	scripted.SetReply("destroy_failing", []Reply{
		{Outcome: Failure, Output: response, Err: errors.New("instance in use")},
	})

	ctx := context.Background()
	result, err := scripted.Destroy(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})

	if err == nil {
		t.Error("Should return error for failing operation")
		return
	}

	if result.Completed {
		t.Error("Destroy should not be completed on failure")
	}
}

// TestRotation tests that multiple calls rotate through replies.
func TestRotation(t *testing.T) {
	scripted := NewProxmoxScriptedProxied(Descriptor{})

	replies := make([]Reply, 3)
	for i := range replies {
		var output struct{ Value int `json:"value"` }
		output.Value = i
		replies[i] = Reply{Outcome: Success, Output: json.Marshal(output)}
	}

	scripted.SetReply("rotation", replies)

	ctx := context.Background()

	for i := 0; i < 3; i++ {
		result, _ := scripted.Inspect(ctx, InstanceReference{AdapterID: "proxmox", ExternalID: "100"})
		
		var output struct{ Value int `json:"value"` }
		json.Unmarshal(result.Output, &output)

		if output.Value != i {
			t.Errorf("Call %d got value %d, want %d", i, output.Value, i)
		}
	}
}

// InstanceReference represents a reference to an instance in a hosting environment.
type InstanceReference struct {
	AdapterID     string `json:"adapter_id"`
	EnvironmentID string `json:"environment_id"`
	ResourceKind  string `json:"resource_kind"`
	ExternalID    string `json:"external_id"`
}

// NetworkInfo represents network information for an instance.
type NetworkInfo struct {
	IPv4 []string `json:"ipv4"`
	IPv6 []string `json:"ipv6"`
}
