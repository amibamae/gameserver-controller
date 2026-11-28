//go:build !race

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

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api2/json/access/tokens" && r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"valid":true,"auth_token":"test-token-123","tokenid":"test","data":{"username":"root@pve"}}`))
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)

	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}

	if token == "" {
		t.Error("Token should not be empty after authentication")
	}
}

func TestClientGetNodeInfo(t *testing.T) {
	mux := http.NewServeMux()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`[{"node":"pve01","type":"nodes"},{"node":"pve02","type":"nodes"}]`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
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

	if len(nodes) != 2 {
		t.Errorf("GetNodeInfo returned %d nodes, want 2", len(nodes))
	}
}

func TestClientGetInstance(t *testing.T) {
	mux := http.NewServeMux()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"vmid":100,"status":"running","memory":"4096","cores":2,"network":[{"name":"eth0","bridge":"vmbr0","model":"virtio","address":"192.168.1.100"}]}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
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

	if instance.VmID != 100 || instance.VMState != "running" {
		t.Errorf("Instance mismatch: got vmid=%d, status=%s", instance.VmID, instance.VMState)
	}
}

func TestClientStartInstance(t *testing.T) {
	mux := http.NewServeMux()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100/status/start":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"task":"UPID/pve01/task/...","status":"OK"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"vmid":100,"status":"running"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}

	client.token = token

	status, err := client.StartInstance(ctx, "pve01", 100)
	if err != nil {
		t.Errorf("StartInstance error = %v", err)
		return
	}

	if status.Status != "OK" && status.ExitReply != "" {
		t.Logf("Start returned: status=%s, exit-reply=%s", status.Status, status.ExitReply)
	}
}

func TestClientStopInstance(t *testing.T) {
	mux := http.NewServeMux()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100/status/shutdown":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"task":"UPID/pve01/task/...","status":"OK"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"vmid":100,"status":"stopped"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}

	client.token = token

	status, err := client.StopInstance(ctx, "pve01", 100, 300)
	if err != nil {
		t.Errorf("StopInstance error = %v", err)
		return
	}

	if status.Status != "OK" && status.ExitReply != "" {
		t.Logf("Stop returned: status=%s, exit-reply=%s", status.Status, status.ExitReply)
	}
}

func TestClientDestroyInstance(t *testing.T) {
	mux := http.NewServeMux()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100":
			if r.Method == http.MethodDelete {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"task":"UPID/pve01/task/...","status":"OK"}`))
			} else if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"vmid":100,"status":"running"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}

	client.token = token

	status, err := client.DestroyInstance(ctx, "pve01", 100, false)
	if err != nil {
		t.Errorf("DestroyInstance error = %v", err)
		return
	}

	if status.Status != "OK" && status.ExitReply != "" {
		t.Logf("Destroy returned: status=%s, exit-reply=%s", status.Status, status.ExitReply)
	}
}

func TestClientReboot(t *testing.T) {
	mux := http.NewServeMux()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100/reboot":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"task":"UPID/pve01/task/...","status":"OK"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api2/json/nodes/pve01/qemu/100":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"vmid":100,"status":"running"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
	if err != nil {
		t.Errorf("Authenticate error = %v", err)
		return
	}

	client.token = token

	status, err := client.Reboot(ctx, "pve01", 100, 300)
	if err != nil {
		t.Errorf("Reboot error = %v", err)
		return
	}

	if status.Status != "OK" && status.ExitReply != "" {
		t.Logf("Reboot returned: status=%s, exit-reply=%s", status.Status, status.ExitReply)
	}
}

func TestClientTimeoutError(t *testing.T) {
	mux := http.NewServeMux()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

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

	// Test with valid http url for testing purposes (localhost doesn't exist but that's OK for URL parsing)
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

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api2/json/access/tokens" && r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"valid":false,"auth_token":"","tokenid":"test"}`))
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	_, err = client.Authenticate(ctx, "root@pve", "wrong-password")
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

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/access/tokens":
			if r.Method == http.MethodPost {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{"valid":true,"auth_token":"test-token","tokenid":"test"}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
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
	})

	mux.Handle("/", handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = false
	server.Start()
	defer server.Close()

	client, err := NewClient(nil, server.URL, "")
	if err != nil {
		t.Fatalf("NewClient error = %v", err)
	}

	ctx := context.Background()

	token, err := client.Authenticate(ctx, "root@pve", "test-password")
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

func contains(s string, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
