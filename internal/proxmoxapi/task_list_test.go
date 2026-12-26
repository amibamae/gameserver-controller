package proxmoxapi

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

const (
	humanUPID    = "UPID:pve01:00001A31:0012D691:5F8A1B30:qmstart:101:mae@pam:"
	shutdownUPID = "UPID:pve01:00001A32:0012D692:5F8A1B31:qmshutdown:101:mae@pam:"
	guest102UPID = "UPID:pve01:00001A33:0012D693:5F8A1B32:qmstart:102:mae@pam:"
)

func TestListGuestTasks(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.Method+" "+r.URL.String(), "GET /api2/json/nodes/pve01/tasks?limit=50&source=all&typefilter=qmstart&vmid=101"; got != want {
			t.Errorf("request = %s, want %s", got, want)
		}
		respond(http.StatusOK, `{"data":[{"upid":"`+testUPID+`","user":"gsc@pve","tokenid":"controller","status":"RUNNING"},{"upid":"`+humanUPID+`","user":"mae@pam","endtime":1767000000,"status":"OK"}]}`)(w, r)
	})
	got, err := client.ListGuestTasks(context.Background(), testTokenBytes, GuestRef{Node: "pve01", VMID: 101}, TaskTypeStart)
	if err != nil {
		t.Fatal(err)
	}
	want := []GuestTask{{UPID: testUPID, User: "gsc@pve!controller", Running: true}, {UPID: humanUPID, User: "mae@pam"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %+v, want %+v", got, want)
	}
}

func TestListGuestTasksRefusals(t *testing.T) {
	guest := GuestRef{Node: "pve01", VMID: 101}
	tests := map[string]struct {
		ref      GuestRef
		taskType string
		status   int
		body     string
		target   error
		message  string
	}{
		"invalid guest":  {GuestRef{Node: "pve01", VMID: 1}, TaskTypeStart, http.StatusOK, `{"data":[]}`, ErrInvalidRequest, "invalid Proxmox VE API request: VMID must be between 100 and 999999999"},
		"other type":     {guest, "qmdestroy", http.StatusOK, `{"data":[]}`, ErrInvalidRequest, "invalid Proxmox VE API request: unsupported task type"},
		"forbidden":      {guest, TaskTypeStart, http.StatusForbidden, ``, ErrProviderReject, "Proxmox VE rejected the request: HTTP status 403"},
		"no list":        {guest, TaskTypeStart, http.StatusOK, `{"data":null}`, ErrInvalidResponse, "invalid Proxmox VE API response"},
		"other guest":    {guest, TaskTypeStart, http.StatusOK, `{"data":[{"upid":"` + guest102UPID + `"}]}`, ErrInvalidResponse, "invalid Proxmox VE API response"},
		"wrong type":     {guest, TaskTypeStart, http.StatusOK, `{"data":[{"upid":"` + shutdownUPID + `"}]}`, ErrInvalidResponse, "invalid Proxmox VE API response"},
		"malformed UPID": {guest, TaskTypeStart, http.StatusOK, `{"data":[{"upid":"x"}]}`, ErrInvalidResponse, "invalid Proxmox VE API response"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tasks, err := newTestClient(t, respond(tt.status, tt.body)).ListGuestTasks(context.Background(), testTokenBytes, tt.ref, tt.taskType)
			wantError(t, err, tt.target, tt.message)
			if tasks != nil {
				t.Fatalf("tasks = %v, want none", tasks)
			}
		})
	}
}

func TestTokenUserAndEndpoint(t *testing.T) {
	user, err := TokenUser([]byte("gsc@pve!controller=00000000-0000-0000-0000-000000000000"))
	if err != nil || user != "gsc@pve!controller" {
		t.Fatalf("TokenUser() = %q, %v", user, err)
	}
	_, err = TokenUser([]byte("not-a-token"))
	wantError(t, err, ErrInvalidRequest, "invalid Proxmox VE API request: malformed API token")
	client, err := NewClient("https://PVE.example.test:8006/api2/json", nil)
	if err != nil || client.Endpoint() != "pve.example.test:8006" {
		t.Fatalf("Endpoint() = %q, %v", client.Endpoint(), err)
	}
}
