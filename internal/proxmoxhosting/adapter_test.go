package proxmoxhosting

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

func TestOnlyTheEnrolledGuestIsAccepted(t *testing.T) {
	const refused = "instance reference is not the Proxmox guest enrolled for this adapter and environment"
	inputs := map[string]string{
		"another VMID":          inputFor("pve01/102"),
		"another node":          inputFor("pve02/101"),
		"VMID alone":            inputFor("101"),
		"digits inside a name":  inputFor("name=my101vm"),
		"leading zero":          inputFor("pve01/0101"),
		"path traversal":        inputFor("pve01/101/../102"),
		"trailing space":        inputFor("pve01/101 "),
		"another adapter":       strings.Replace(inputFor("pve01/101"), testAdapterID, "hosting.other", 1),
		"another environment":   strings.Replace(inputFor("pve01/101"), `"staging"`, `"production"`, 1),
		"another resource kind": strings.Replace(inputFor("pve01/101"), `"instance"`, `"task"`, 1),
	}
	for name, input := range inputs {
		for _, capability := range []string{capabilityInspect, capabilityStart, capabilityStop} {
			t.Run(name+"/"+capability, func(t *testing.T) {
				f := newFixture(t, testCredentials{}, map[string][]reply{})
				_, err := f.registry.Invoke(context.Background(), testAdapterID, request(capability, input))
				if err == nil || err.Error() != refused {
					t.Fatalf("error = %v, want %q", err, refused)
				}
				f.checkCalls(t, name)
			})
		}
	}
}

func TestInvokeRefusesBeforeSendingAnything(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{})
	unauthorized := request(capabilityStart, inputFor("pve01/101"))
	unauthorized.Params.RequestContext.SecretRefs = nil
	extraField := request(capabilityStart, strings.Replace(inputFor("pve01/101"), "{", `{"force":true,`, 1))
	trailing := request(capabilityStart, inputFor("pve01/101")+"{}")
	tests := []struct {
		name    string
		ctx     context.Context
		request adapter.InvokeRequest
		message string
	}{
		{"no context", nil, request(capabilityStart, inputFor("pve01/101")), "Proxmox hosting adapter and invocation context are required"},
		{"token not authorized", context.Background(), unauthorized, "the Proxmox API token reference is not authorized for this invocation"},
		{"destroy", context.Background(), request("hosting.instance.destroy", inputFor("pve01/101")), "unsupported Proxmox hosting capability"},
		{"unknown field", context.Background(), extraField, "invalid Proxmox instance input"},
		{"trailing data", context.Background(), trailing, "invalid Proxmox instance input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.adapter.Invoke(tt.ctx, tt.request); err == nil || err.Error() != tt.message {
				t.Fatalf("error = %v, want %q", err, tt.message)
			}
			f.checkCalls(t, tt.name)
		})
	}
}

func TestOverlappingCallSendsNothing(t *testing.T) {
	f := newFixture(t, testCredentials{}, map[string][]reply{})
	f.adapter.turn <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	const want = "another call to this Proxmox guest is still running; nothing was sent"
	if _, err := f.adapter.Invoke(ctx, request(capabilityStart, inputFor("pve01/101"))); err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	f.checkCalls(t, "overlapping start")
}

func TestInspectStates(t *testing.T) {
	tests := map[string]struct {
		reply reply
		state string
	}{
		"running":    {running, stateActive},
		"stopped":    {stopped, stateStopped},
		"paused":     {guestReply("running", "paused"), stateUnknown},
		"new status": {guestReply("hibernating", ""), stateUnknown},
		"locked":     {ok(`{"data":{"vmid":101,"name":"paper-staging","status":"stopped","lock":"backup"}}`), stateUnknown},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {tt.reply}})
			f.checkInspect(t, name, tt.state)
			if !f.proxmox.auth["PVEAPIToken="+testToken] || len(f.proxmox.auth) != 1 {
				t.Fatal("the request did not carry exactly the configured API token")
			}
		})
	}
}

// TestUnreadableGuestIsNeverReportedAsGone also covers start and stop: a
// guest whose state was not read gets no power request.
func TestUnreadableGuestIsNeverReportedAsGone(t *testing.T) {
	const failed = "Proxmox guest inspection failed; the guest state is unknown"
	tests := map[string]struct {
		reply   reply
		message string
	}{
		"lost reply":     {lost, failed},
		"not found":      {reply{http.StatusNotFound, ""}, failed},
		"server error":   {reply{http.StatusInternalServerError, ""}, failed},
		"unauthorized":   {reply{http.StatusUnauthorized, ""}, failed},
		"another VMID":   {ok(`{"data":{"vmid":102,"name":"paper-staging","status":"stopped"}}`), failed},
		"reused VMID":    {ok(`{"data":{"vmid":101,"name":"someone-else","status":"stopped"}}`), "the Proxmox guest's name does not match the enrolled guest"},
		"invalid answer": {ok(`{"data":null}`), failed},
	}
	for name, tt := range tests {
		for _, capability := range []string{capabilityInspect, capabilityStart, capabilityStop} {
			t.Run(name+"/"+capability, func(t *testing.T) {
				f := newFixture(t, testCredentials{}, map[string][]reply{statusPath: {tt.reply}})
				_, err := f.invoke(capability)
				if err == nil || err.Error() != tt.message {
					t.Fatalf("error = %v, want %q", err, tt.message)
				}
				for _, call := range f.proxmox.takeCalls() {
					if call != statusPath {
						t.Fatalf("unexpected request %q", call)
					}
				}
			})
		}
	}
}

func TestNewRejectsIncompleteConfiguration(t *testing.T) {
	client, err := proxmoxapi.NewClient("https://pve.example.test:8006", nil)
	if err != nil {
		t.Fatal(err)
	}
	const (
		identity = "Proxmox hosting adapter needs an adapter ID, environment ID, and API token reference"
		guest    = "Proxmox hosting adapter needs the enrolled guest's node, VMID, and name"
		shutdown = "Proxmox hosting shutdown timeout must be between 1 second and 5 minutes"
		wait     = "Proxmox hosting task wait must be positive and at most 5 minutes, with a positive poll interval"
	)
	tests := map[string]struct {
		change  func(*Config)
		message string
	}{
		"adapter ID":       {func(c *Config) { c.AdapterID = "" }, identity},
		"environment ID":   {func(c *Config) { c.EnvironmentID = "" }, identity},
		"token reference":  {func(c *Config) { c.APITokenRef = "" }, identity},
		"node":             {func(c *Config) { c.Node = "" }, guest},
		"VMID":             {func(c *Config) { c.VMID = 0 }, guest},
		"name":             {func(c *Config) { c.VMName = "" }, guest},
		"no shutdown time": {func(c *Config) { c.ShutdownTimeout = 0 }, shutdown},
		"long shutdown":    {func(c *Config) { c.ShutdownTimeout = 5*time.Minute + 1 }, shutdown},
		"no task wait":     {func(c *Config) { c.TaskWait = 0 }, wait},
		"long task wait":   {func(c *Config) { c.TaskWait = 5*time.Minute + 1 }, wait},
		"no poll interval": {func(c *Config) { c.PollInterval = 0 }, wait},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			config := testConfig()
			tt.change(&config)
			if _, err := New(config, "1.0.0", testCredentials{}, client, &storeFaults{}); err == nil || err.Error() != tt.message {
				t.Fatalf("error = %v, want %q", err, tt.message)
			}
		})
	}
	const dependencies = "Proxmox hosting adapter needs a protocol version, a credential resolver, and an API client"
	for name, build := range map[string]func() (*Adapter, error){
		"version":     func() (*Adapter, error) { return New(testConfig(), "", testCredentials{}, client, &storeFaults{}) },
		"credentials": func() (*Adapter, error) { return New(testConfig(), "1.0.0", nil, client, &storeFaults{}) },
		"client":      func() (*Adapter, error) { return New(testConfig(), "1.0.0", testCredentials{}, nil, &storeFaults{}) },
	} {
		if _, err := build(); err == nil || err.Error() != dependencies {
			t.Fatalf("missing %s: error = %v, want %q", name, err, dependencies)
		}
	}
}

func TestCredentialFailures(t *testing.T) {
	unavailable := newFixture(t, testCredentials{err: errors.New("no credential")}, map[string][]reply{})
	unavailable.checkError(t, "start without a token", capabilityStart, "Proxmox guest inspection failed; the guest state is unknown")
}
