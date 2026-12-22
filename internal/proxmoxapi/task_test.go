package proxmoxapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func taskBody(status, exit string) string {
	body := `{"data":{"upid":"` + testUPID + `","node":"pve01","type":"qmstart","id":"101","user":"gsc@pve!controller","status":"` + status + `"`
	if exit != "" {
		body += `,"exitstatus":"` + exit + `"`
	}
	return body + `}}`
}

func TestParseUPID(t *testing.T) {
	parts, ok := parseUPID(testUPID)
	if !ok || parts != (upidParts{node: "pve01", taskType: "qmstart", id: "101"}) {
		t.Fatalf("parseUPID() = %+v, %v", parts, ok)
	}
	invalid := []string{
		"",
		"UPID:pve01:00001A2B:0012D687:5F8A1B2C:qmstart:101:gsc@pve",
		"UPID:pve/01:00001A2B:0012D687:5F8A1B2C:qmstart:101:gsc@pve:",
		"UPID:pve01:zz:0012D687:5F8A1B2C:qmstart:101:gsc@pve:",
		"UPID:pve01:00001A2B:0012D687:5F8A1B2C:qmstart:101:gsc@pve:" + strings.Repeat("x", 256),
	}
	for _, upid := range invalid {
		if _, ok := parseUPID(upid); ok {
			t.Fatalf("parseUPID(%q) accepted", upid)
		}
	}
}

func TestTaskStatus(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api2/json/nodes/pve01/tasks/"+testUPID+"/status" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		respond(http.StatusOK, taskBody("stopped", "OK"))(w, r)
	})
	status, err := client.TaskStatus(context.Background(), testTokenBytes, testUPID)
	if err != nil {
		t.Fatalf("TaskStatus() error = %v", err)
	}
	want := TaskStatus{UPID: testUPID, Node: "pve01", Type: "qmstart", ID: "101", User: "gsc@pve!controller", Status: "stopped", ExitStatus: "OK"}
	if status != want {
		t.Fatalf("TaskStatus() = %+v, want %+v", status, want)
	}
}

func TestTaskStatusRejectsInvalidInputsAndOtherTasks(t *testing.T) {
	other := `{"data":{"upid":"UPID:pve01:00001A2C:0012D687:5F8A1B2C:qmstart:101:gsc@pve:","status":"stopped"}}`
	client := newTestClient(t, respond(http.StatusOK, other))
	_, err := client.TaskStatus(context.Background(), testTokenBytes, "UPID:../../x")
	wantError(t, err, ErrInvalidRequest, "invalid Proxmox VE API request: invalid task ID")
	_, err = client.TaskStatus(context.Background(), testTokenBytes, testUPID)
	if !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("other task: error = %v, want ErrInvalidResponse", err)
	}
	_, err = failingClient(t).TaskStatus(context.Background(), testTokenBytes, testUPID)
	wantError(t, err, ErrRequestFailed, "Proxmox VE API request failed")
}

func TestTaskStatusOutcomes(t *testing.T) {
	cases := []struct {
		status    TaskStatus
		finished  bool
		succeeded bool
	}{
		{TaskStatus{Status: "running"}, false, false},
		{TaskStatus{Status: "stopped", ExitStatus: "OK"}, true, true},
		{TaskStatus{Status: "stopped", ExitStatus: "WARNINGS: 1"}, true, false},
		{TaskStatus{Status: "stopped", ExitStatus: "VM 101 already running"}, true, false},
	}
	for _, tc := range cases {
		if tc.status.Finished() != tc.finished || tc.status.Succeeded() != tc.succeeded {
			t.Fatalf("%+v: Finished() = %v, Succeeded() = %v", tc.status, tc.status.Finished(), tc.status.Succeeded())
		}
	}
}

func TestWaitForTaskPollsUntilStopped(t *testing.T) {
	polls := 0
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls < 3 {
			respond(http.StatusOK, taskBody("running", ""))(w, r)
			return
		}
		respond(http.StatusOK, taskBody("stopped", "OK"))(w, r)
	})
	status, err := client.WaitForTask(context.Background(), testTokenBytes, testUPID, time.Millisecond)
	if err != nil || !status.Succeeded() || polls != 3 {
		t.Fatalf("WaitForTask() = %+v, %v after %d polls", status, err, polls)
	}
}

func TestWaitForTaskStopsOnReadError(t *testing.T) {
	client := newTestClient(t, respond(http.StatusForbidden, `{"data":null}`))
	_, err := client.WaitForTask(context.Background(), testTokenBytes, testUPID, time.Millisecond)
	wantError(t, err, ErrProviderReject, "Proxmox VE rejected the request: HTTP status 403")
}

func TestWaitForTaskKeepsTheLastStatusOnError(t *testing.T) {
	polls := 0
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls == 1 {
			respond(http.StatusOK, taskBody("running", ""))(w, r)
			return
		}
		respond(http.StatusForbidden, `{"data":null}`)(w, r)
	})
	status, err := client.WaitForTask(context.Background(), testTokenBytes, testUPID, time.Millisecond)
	wantError(t, err, ErrProviderReject, "Proxmox VE rejected the request: HTTP status 403")
	if status.Status != "running" || polls != 2 {
		t.Fatalf("WaitForTask() = %+v after %d polls", status, polls)
	}
}

func TestWaitForTaskReportsInterruption(t *testing.T) {
	client := newTestClient(t, respond(http.StatusOK, taskBody("running", "")))
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	status, err := client.WaitForTask(ctx, testTokenBytes, testUPID, time.Hour)
	wantError(t, err, ErrTaskWaitInterrupted, "Proxmox VE task wait interrupted: context deadline exceeded")
	if !errors.Is(err, context.DeadlineExceeded) || status.Status != "running" {
		t.Fatalf("WaitForTask() = %+v, %v", status, err)
	}
}

func TestWaitForTaskRejectsInvalidInterval(t *testing.T) {
	client := newTestClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("request was dispatched")
	})
	for _, interval := range []time.Duration{0, -time.Second, 25 * time.Hour} {
		_, err := client.WaitForTask(context.Background(), testTokenBytes, testUPID, interval)
		wantError(t, err, ErrInvalidRequest, "invalid Proxmox VE API request: poll interval must be positive and at most 24 hours")
	}
}
