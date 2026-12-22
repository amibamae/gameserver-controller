package proxmoxapi

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

const testUPID = "UPID:pve01:00001A2B:0012D687:5F8A1B2C:qmstart:101:gsc@pve!controller:"

var testGuest = GuestRef{Node: "pve01", VMID: 101}

func TestListVMs(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api2/json/nodes/pve01/qemu" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		respond(http.StatusOK, `{"data":[{"vmid":101,"name":"paper","status":"running","tags":"gsc;staging","uptime":42},{"vmid":102,"name":"other","status":"stopped"}]}`)(w, r)
	})
	vms, err := client.ListVMs(context.Background(), testTokenBytes, "pve01")
	if err != nil {
		t.Fatalf("ListVMs() error = %v", err)
	}
	want := VM{VMID: 101, Name: "paper", Status: "running", Tags: "gsc;staging", Uptime: 42}
	if len(vms) != 2 || vms[0] != want || vms[1].VMID != 102 {
		t.Fatalf("ListVMs() = %+v", vms)
	}
}

func TestListVMsRejectsInvalidInputAndResponse(t *testing.T) {
	client := newTestClient(t, respond(http.StatusOK, `{"data":[{"vmid":99,"status":"running"}]}`))
	_, err := client.ListVMs(context.Background(), testTokenBytes, "pve/01")
	wantError(t, err, ErrInvalidRequest, "invalid Proxmox VE API request: invalid node name")
	_, err = client.ListVMs(context.Background(), testTokenBytes, "pve01")
	if !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("out-of-range VMID: error = %v, want ErrInvalidResponse", err)
	}
	_, err = failingClient(t).ListVMs(context.Background(), testTokenBytes, "pve01")
	wantError(t, err, ErrRequestFailed, "Proxmox VE API request failed")
}

func TestFilterVMsByTag(t *testing.T) {
	vms := []VM{
		{VMID: 101, Tags: "gsc;staging"},
		{VMID: 102, Tags: "gsc-old"},
		{VMID: 103, Tags: "a,gsc b"},
		{VMID: 104},
	}
	matches := FilterVMsByTag(vms, "gsc")
	if len(matches) != 2 || matches[0].VMID != 101 || matches[1].VMID != 103 {
		t.Fatalf("FilterVMsByTag() = %+v", matches)
	}
	if FilterVMsByTag(vms, "") != nil {
		t.Fatal("empty tag matched a guest")
	}
}

func TestVMStatus(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api2/json/nodes/pve01/qemu/101/status/current" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		respond(http.StatusOK, `{"data":{"vmid":101,"name":"paper","status":"running","qmpstatus":"paused","lock":"backup"}}`)(w, r)
	})
	vm, err := client.VMStatus(context.Background(), testTokenBytes, testGuest)
	if err != nil {
		t.Fatalf("VMStatus() error = %v", err)
	}
	want := VM{VMID: 101, Name: "paper", Status: "running", QMPStatus: "paused", Lock: "backup"}
	if vm != want {
		t.Fatalf("VMStatus() = %+v, want %+v", vm, want)
	}
}

func TestVMStatusRejectsInvalidRefsAndOtherGuests(t *testing.T) {
	client := newTestClient(t, respond(http.StatusOK, `{"data":{"vmid":102,"status":"running"}}`))
	_, err := client.VMStatus(context.Background(), testTokenBytes, GuestRef{Node: "", VMID: 101})
	wantError(t, err, ErrInvalidRequest, "invalid Proxmox VE API request: invalid node name")
	for _, vmid := range []int{0, 99, 1000000000} {
		_, err = client.VMStatus(context.Background(), testTokenBytes, GuestRef{Node: "pve01", VMID: vmid})
		wantError(t, err, ErrInvalidRequest, "invalid Proxmox VE API request: VMID must be between 100 and 999999999")
	}
	_, err = client.VMStatus(context.Background(), testTokenBytes, testGuest)
	if !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("other guest: error = %v, want ErrInvalidResponse", err)
	}
	_, err = failingClient(t).VMStatus(context.Background(), testTokenBytes, testGuest)
	wantError(t, err, ErrRequestFailed, "Proxmox VE API request failed")
}

// lifecycleCase is one guest power mutation under test.
type lifecycleCase struct {
	name   string
	suffix string
	form   string
	task   string
	invoke func(*Client, GuestRef) (string, error)
}

// taskID is a UPID for the given node, task type and guest ID.
func taskID(node, taskType, id string) string {
	return "UPID:" + node + ":00001A2B:0012D687:5F8A1B2C:" + taskType + ":" + id + ":gsc@pve!controller:"
}

var lifecycleCases = []lifecycleCase{
	{"start", "start", "", "qmstart", func(c *Client, ref GuestRef) (string, error) {
		return c.StartVM(context.Background(), testTokenBytes, ref)
	}},
	{"shutdown", "shutdown", "timeout=90", "qmshutdown", func(c *Client, ref GuestRef) (string, error) {
		return c.ShutdownVM(context.Background(), testTokenBytes, ref, 90*time.Second)
	}},
	{"reboot", "reboot", "timeout=60", "qmreboot", func(c *Client, ref GuestRef) (string, error) {
		return c.RebootVM(context.Background(), testTokenBytes, ref, time.Minute)
	}},
}

func TestLifecycleMutationsSendOnePostAndReturnUPID(t *testing.T) {
	for _, tc := range lifecycleCases {
		calls, want := 0, taskID("pve01", tc.task, "101")
		client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			if err := r.ParseForm(); err != nil {
				t.Errorf("%s: ParseForm() error = %v", tc.name, err)
			}
			wantPath := "/api2/json/nodes/pve01/qemu/101/status/" + tc.suffix
			if r.Method != http.MethodPost || r.URL.Path != wantPath || r.PostForm.Encode() != tc.form {
				t.Errorf("%s: request = %s %s %q", tc.name, r.Method, r.URL.Path, r.PostForm.Encode())
			}
			if got := r.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
				t.Errorf("%s: Content-Type = %q", tc.name, got)
			}
			respond(http.StatusOK, `{"data":"`+want+`"}`)(w, r)
		})
		upid, err := tc.invoke(client, testGuest)
		if err != nil || upid != want || calls != 1 {
			t.Fatalf("%s: = %q, %v after %d calls", tc.name, upid, err, calls)
		}
	}
}

func TestLifecycleMutationsReportUnknownOutcomes(t *testing.T) {
	noTask := "Proxmox VE mutation outcome is unknown: response has no valid task ID"
	cases := []struct {
		status  int
		body    string
		target  error
		message string
	}{
		{http.StatusInternalServerError, `{"data":null}`, ErrOutcomeUnknown, "Proxmox VE mutation outcome is unknown: HTTP status 500"},
		{http.StatusRequestTimeout, `{"data":null}`, ErrOutcomeUnknown, "Proxmox VE mutation outcome is unknown: HTTP status 408"},
		{http.StatusForbidden, `{"data":null}`, ErrProviderReject, "Proxmox VE rejected the request: HTTP status 403"},
		{http.StatusOK, `{"data":null}`, ErrOutcomeUnknown, noTask},
		{http.StatusOK, `{"data":"not-a-upid"}`, ErrOutcomeUnknown, noTask},
	}
	for _, tc := range lifecycleCases {
		for _, want := range cases {
			client := newTestClient(t, respond(want.status, want.body))
			_, err := tc.invoke(client, testGuest)
			wantError(t, err, want.target, want.message)
		}
		for _, other := range []string{taskID("pve02", tc.task, "101"), taskID("pve01", tc.task, "102"), taskID("pve01", "hastart", "101")} {
			_, err := tc.invoke(newTestClient(t, respond(http.StatusOK, `{"data":"`+other+`"}`)), testGuest)
			wantError(t, err, ErrOutcomeUnknown, noTask)
		}
		_, err := tc.invoke(failingClient(t), testGuest)
		wantError(t, err, ErrOutcomeUnknown, "Proxmox VE mutation outcome is unknown")
	}
}

func TestLifecycleMutationsRejectInvalidInputsBeforeDispatch(t *testing.T) {
	client := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("request was dispatched")
	})
	for _, tc := range lifecycleCases {
		_, err := tc.invoke(client, GuestRef{Node: "pve01", VMID: 5})
		wantError(t, err, ErrInvalidRequest, "invalid Proxmox VE API request: VMID must be between 100 and 999999999")
	}
	timeoutMessage := "invalid Proxmox VE API request: timeout must be between 1 second and 24 hours"
	for _, timeout := range []time.Duration{0, 999 * time.Millisecond, 25 * time.Hour} {
		_, err := client.ShutdownVM(context.Background(), testTokenBytes, testGuest, timeout)
		wantError(t, err, ErrInvalidRequest, timeoutMessage)
		_, err = client.RebootVM(context.Background(), testTokenBytes, testGuest, timeout)
		wantError(t, err, ErrInvalidRequest, timeoutMessage)
	}
}
