package proxmoxapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientAuthentication(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api2/json/access/tokens" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token-123;exp=1735689600","tokenid":"test"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}

	if token != "test-token-123;exp=1735689600" {
		t.Errorf("token = %s, want test-token-123", token)
	}
}

func TestClientGetNodeInfo(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token","tokenid":"test"}}`))
				return
			}
		case "/api2/json/nodes":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`[{"node":"pve01","apiport":8006,"apisshkey":"","apiouser":"admin"}]`))
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}
	client.token = token

	nodes, err := client.GetNodeInfo(ctx)
	if err != nil {
		t.Errorf("GetNodeInfo error = %v", err)
		return
	}

	if len(nodes) != 1 {
		t.Errorf("GetNodeInfo returned %d nodes, want 1", len(nodes))
		return
	}

	if nodes[0].Node != "pve01" {
		t.Errorf("node = %s, want pve01", nodes[0].Node)
	}
}

func TestClientGetInstance(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token","tokenid":"test"}}`))
				return
			}
		case "/api2/json/nodes/pve01/qemu/100":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"vmid":100,"name":"test-vm","status":"running","vmstate":"run","uptime":"1d","memory":"4096","cores":2,"template":false,"qemuagent":true,"startup":"lazy","description":"Test VM"}`))
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}
	client.token = token

	instance, err := client.GetInstance(ctx, "pve01", 100)
	if err != nil {
		t.Errorf("GetInstance error = %v", err)
		return
	}

	if instance.Name != "test-vm" {
		t.Errorf("instance name = %s, want test-vm", instance.Name)
	}

	if instance.VMID != 100 {
		t.Errorf("instance vmid = %d, want 100", instance.VMID)
	}
}

func TestClientStartInstance(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token","tokenid":"test"}}`))
				return
			}
		case "/api2/json/nodes/pve01/tasks/vm.start/100":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				w.Write([]byte(`{"data":"task-pve01-1234567890"}`))
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}
	client.token = token

	taskID, err := client.StartInstance(ctx, "pve01", 100)
	if err != nil {
		t.Errorf("StartInstance error = %v", err)
		return
	}

	if taskID != "task-pve01-1234567890" {
		t.Errorf("taskID = %s, want task-pve01-1234567890", taskID)
	}
}

func TestClientStopInstance(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token","tokenid":"test"}}`))
				return
			}
		case "/api2/json/nodes/pve01/tasks/vm.shutdown/100?timeout=60":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				w.Write([]byte(`{"data":"task-pve01-9876543210"}`))
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}
	client.token = token

	taskID, err := client.StopInstance(ctx, "pve01", 100, 60)
	if err != nil {
		t.Errorf("StopInstance error = %v", err)
		return
	}

	if taskID != "task-pve01-9876543210" {
		t.Errorf("taskID = %s, want task-pve01-9876543210", taskID)
	}
}

func TestClientDestroyInstance(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token","tokenid":"test"}}`))
				return
			}
		case "/api2/json/nodes/pve01/qemu/100":
			if r.Method == http.MethodDelete {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				w.Write([]byte(`{"data":"task-pve01-5555555555"}`))
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}
	client.token = token

	taskID, err := client.DestroyInstance(ctx, "pve01", 100, false)
	if err != nil {
		t.Errorf("DestroyInstance error = %v", err)
		return
	}

	if taskID != "task-pve01-5555555555" {
		t.Errorf("taskID = %s, want task-pve01-5555555555", taskID)
	}
}

func TestClientReboot(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token","tokenid":"test"}}`))
				return
			}
		case "/api2/json/nodes/pve01/tasks/vm.reboot/100?timeout=60":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				w.Write([]byte(`{"data":"task-pve01-7777777777"}`))
				return
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}
	client.token = token

	taskID, err := client.Reboot(ctx, "pve01", 100, 60)
	if err != nil {
		t.Errorf("Reboot error = %v", err)
		return
	}

	if taskID != "task-pve01-7777777777" {
		t.Errorf("taskID = %s, want task-pve01-7777777777", taskID)
	}
}

func TestClientTimeoutError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	_, err := NewClient(nil, "https://example.com/api2/json", "") // Valid URL but invalid hostname for testing
	if err != nil {
		t.Fatalf("NewClient should not fail for example.com: %v", err)
	}

	client, _ := NewClient(nil, "http://127.0.0.1/api2/json", "")
	
	_, err = client.GetNodeInfo(ctx)
	if err == nil {
		t.Error("Should timeout on GetNodeInfo")
		return
	}
}

func TestClientInvalidURL(t *testing.T) {
	_, err := NewClient(nil, "https://example.com/invalid-path", "") // Path other than /api2/json
	if err == nil {
		t.Error("Should reject URL path that differs from /api2/json")
		return
	}

	// Test with valid http url for testing purposes (should succeed)
	_, err = NewClient(nil, "http://127.0.0.1/api2/json", "")
	if err != nil {
		t.Errorf("Should accept http URL for testing: %v", err)
		return
	}

	// Test with valid https url (production use case)
	_, err = NewClient(nil, "https://pve.proxmox.com/api2/json", "")
	if err != nil {
		t.Errorf("Should accept https URL: %v", err)
		return
	}
}

func TestClientAuthenticationFailure(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api2/json/access/tokens" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"data":{}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	_, err = client.Authenticate(ctx, "root@pam", "wrong-password")
	if err == nil {
		t.Error("Should return authentication error")
		return
	}

	// Check for various authentication error patterns
	errStr := err.Error()
	if !strings.Contains(errStr, "authentication") && !strings.Contains(errStr, "rejected the request") && !strings.Contains(errStr, "HTTP 401") {
		t.Errorf("Error should mention authentication or rejection: got %v", err)
	}
}

func TestClientListInstancesByTag(t *testing.T) {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"data":{"username":"root@pam","auth_token":"test-token","tokenid":"test"}}`))
				return
			}
		case "/api2/json/nodes/pve01/qemu":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				// Always return VM list - tag filtering is optional
				w.Write([]byte(`[{"vmid":100,"status":"running","name":"test-vm-1"},{"vmid":101,"status":"stopped"}]`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL+"/api2/json", "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()
	token, err := client.Authenticate(ctx, "root@pam", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}
	client.token = token

	instances, err := client.ListInstancesByTag(ctx, "pve01", "")
	if err != nil {
		t.Errorf("ListInstancesByTag error = %v", err)
		return
	}

	if len(instances) != 2 {
		t.Errorf("ListInstancesByTag returned %d instances, want 2", len(instances))
	}
}
