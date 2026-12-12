package stagingattach

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

const (
	stagingTokenFixture = "audit@pve!status=example-fixture"
	stagingTokenRef     = "systemd-credential://proxmox-staging-audit"
	stagingVMStatusPath = "/api2/json/nodes/staging-node/qemu/410/status/current"
)

type credentialFunc func(string, func([]byte) error) error

func (f credentialFunc) WithCredential(ref string, use func([]byte) error) error {
	return f(ref, use)
}

func TestVerifyProxmoxReadsExactVMStatus(t *testing.T) {
	tests := []struct {
		name   string
		change func(*proxmoxapi.VM)
		want   string
	}{
		{"identity and eligibility confirmed", func(*proxmoxapi.VM) {}, ""},
		{"wrong vmid", func(vm *proxmoxapi.VM) { vm.VMID++ }, "could not verify staging Proxmox VM status"},
		{"missing vmid", func(vm *proxmoxapi.VM) { vm.VMID = 0 }, "could not verify staging Proxmox VM status"},
		{"wrong name", func(vm *proxmoxapi.VM) { vm.Name = "Staging-paper" }, "staging Proxmox VM name does not match the configured name"},
		{"stopped guest", func(vm *proxmoxapi.VM) { vm.Status = "stopped" }, "staging Proxmox VM and QMP must both be running"},
		{"paused guest", func(vm *proxmoxapi.VM) { vm.QMPStatus = "paused" }, "staging Proxmox VM and QMP must both be running"},
		{"missing qmp status", func(vm *proxmoxapi.VM) { vm.QMPStatus = "" }, "staging Proxmox VM and QMP must both be running"},
		{"locked guest", func(vm *proxmoxapi.VM) { vm.Lock = "backup" }, "staging Proxmox VM must be unlocked"},
		{"missing tag", func(vm *proxmoxapi.VM) { vm.Tags = "other" }, "staging Proxmox VM requires the gsc-staging tag"},
		{"lookalike tag", func(vm *proxmoxapi.VM) { vm.Tags = "pre-gsc-staging;gsc-staging-bak;GSC-STAGING" }, "staging Proxmox VM requires the gsc-staging tag"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vm := proxmoxapi.VM{VMID: 410, Name: "staging-paper", Status: "running", QMPStatus: "running", Tags: "mojang;gsc-staging;isolated"}
			tc.change(&vm)
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assertStagingStatusRequest(t, r)
				if err := json.NewEncoder(w).Encode(map[string]proxmoxapi.VM{"data": vm}); err != nil {
					t.Error("failed to write synthetic VM status")
				}
			}))
			defer server.Close()
			err := VerifyProxmox(t.Context(), proxmoxSettings(server.URL), stagingCredential(t), server.Client())
			assertStagingProxmoxError(t, err, tc.want)
			if calls.Load() != 1 {
				t.Errorf("made %d Proxmox calls, want one status read", calls.Load())
			}
		})
	}
}

func TestVerifyProxmoxRejectsInvalidInputsBeforeStatusRead(t *testing.T) {
	tests := []struct {
		name       string
		change     func(*config.StagingAttachment)
		credential proxmoxCredentials
		want       string
	}{
		{"HTTP", func(s *config.StagingAttachment) { s.Endpoint = "http://pve.example.invalid" }, nil, "staging attachment: endpoint must be an HTTPS origin with optional /api2/json path"},
		{"credential path", func(s *config.StagingAttachment) { s.ProxmoxTokenRef = "systemd-credential://../private" }, nil, "staging attachment: proxmox_token_ref must reference a systemd credential as systemd-credential://NAME"},
		{"missing credential accessor", func(*config.StagingAttachment) {}, nil, "staging Proxmox credential is unavailable"},
		{"callback bypassed", func(*config.StagingAttachment) {}, credentialFunc(func(string, func([]byte) error) error { return nil }), "staging Proxmox credential is unavailable"},
		{"accessor failure redacted", func(*config.StagingAttachment) {}, credentialFunc(func(string, func([]byte) error) error { return errors.New(stagingTokenFixture) }), "staging Proxmox credential is unavailable"},
		{"invalid token", func(*config.StagingAttachment) {}, credentialFunc(func(_ string, use func([]byte) error) error { return use([]byte("invalid-token")) }), "could not verify staging Proxmox VM status"},
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("invalid inputs caused a Proxmox request")
	}))
	defer server.Close()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := proxmoxSettings(server.URL)
			tc.change(&settings)
			err := VerifyProxmox(t.Context(), settings, tc.credential, server.Client())
			assertStagingProxmoxError(t, err, tc.want)
		})
	}
}

func TestVerifyProxmoxUsesSystemTrustWhenClientIsNil(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("status read reached a server with an untrusted certificate")
	}))
	defer server.Close()
	err := VerifyProxmox(t.Context(), proxmoxSettings(server.URL), stagingCredential(t), nil)
	assertStagingProxmoxError(t, err, "could not verify staging Proxmox VM status")
}

func TestVerifyProxmoxRejectsRedirectAndRedactsProviderFailures(t *testing.T) {
	redirectTarget := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("Proxmox status redirect was followed")
	}))
	defer redirectTarget.Close()
	for _, status := range []int{http.StatusFound, http.StatusForbidden, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertStagingStatusRequest(t, r)
				w.Header().Set("Location", redirectTarget.URL)
				w.WriteHeader(status)
				if _, err := w.Write([]byte(stagingTokenFixture)); err != nil {
					t.Error("failed to write synthetic provider response")
				}
			}))
			defer server.Close()
			err := VerifyProxmox(t.Context(), proxmoxSettings(server.URL), stagingCredential(t), server.Client())
			assertStagingProxmoxError(t, err, "could not verify staging Proxmox VM status")
		})
	}
}

func proxmoxSettings(endpoint string) config.StagingAttachment {
	return config.StagingAttachment{
		Endpoint: endpoint, Node: "staging-node", VMID: 410, VMName: "staging-paper",
		UnitID: "staging-paper.service", ReleaseID: "paper-1.21.1", ProxmoxTokenRef: stagingTokenRef,
	}
}

func stagingCredential(t *testing.T) proxmoxCredentials {
	t.Helper()
	return credentialFunc(func(reference string, use func([]byte) error) error {
		if reference != stagingTokenRef {
			t.Error("used an unexpected credential reference")
		}
		return use([]byte(stagingTokenFixture + "\n"))
	})
}

func assertStagingStatusRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.RequestURI() != stagingVMStatusPath || r.ContentLength != 0 {
		t.Error("expected one GET of the exact configured VM status without a request body")
	}
	if r.Header.Get("Authorization") != "PVEAPIToken="+stagingTokenFixture {
		t.Error("status request did not use the expected authorization header")
	}
}

func assertStagingProxmoxError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatalf("expected successful VM verification, got %v", err)
		}
		return
	}
	if err == nil || err.Error() != want {
		t.Fatalf("unexpected VM verification result, want %q", want)
	}
}
