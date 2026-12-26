package proxmoxapi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// ErrTaskWaitInterrupted reports that WaitForTask stopped before the task
// finished. The task itself may still complete; reconcile before retrying.
var ErrTaskWaitInterrupted = errors.New("Proxmox VE task wait interrupted")

// upidPattern matches UPID:node:pid:pstart:starttime:type:id:user: and
// captures the node, task type, ID and user.
var upidPattern = regexp.MustCompile(`^UPID:([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?):[0-9A-Fa-f]{8,16}:[0-9A-Fa-f]{8,16}:[0-9A-Fa-f]{8,16}:([A-Za-z0-9_-]+):([A-Za-z0-9._-]*):([^\s:/]+):$`)

type upidParts struct {
	node, taskType, id string
}

func parseUPID(upid string) (upidParts, bool) {
	if len(upid) > 256 {
		return upidParts{}, false
	}
	match := upidPattern.FindStringSubmatch(upid)
	if match == nil {
		return upidParts{}, false
	}
	return upidParts{node: match[1], taskType: match[3], id: match[4]}, true
}

// TaskStatus is the state of one asynchronous Proxmox task, from GET
// /nodes/{node}/tasks/{upid}/status. Status is "running" or "stopped";
// ExitStatus is set once the task stopped and is "OK" only on success.
type TaskStatus struct {
	UPID       string `json:"upid"`
	Node       string `json:"node"`
	Type       string `json:"type"`
	ID         string `json:"id"`
	User       string `json:"user"`
	Status     string `json:"status"`
	ExitStatus string `json:"exitstatus,omitempty"`
}

// Finished reports whether the task has stopped running.
func (t TaskStatus) Finished() bool {
	return t.Status == "stopped"
}

// Succeeded reports whether the task stopped with exit status "OK". A task
// that finished with warnings ("WARNINGS: n") or an error did not succeed.
func (t TaskStatus) Succeeded() bool {
	return t.Finished() && t.ExitStatus == "OK"
}

// TaskStatus reads the state of the task with the given UPID. The node is
// taken from the UPID, and a response for a different task is invalid.
func (c *Client) TaskStatus(ctx context.Context, token []byte, upid string) (TaskStatus, error) {
	parts, ok := parseUPID(upid)
	if !ok {
		return TaskStatus{}, fmt.Errorf("%w: invalid task ID", ErrInvalidRequest)
	}
	status, err := getData[TaskStatus](ctx, c, token, "nodes/"+parts.node+"/tasks/"+upid+"/status")
	if err != nil {
		return TaskStatus{}, err
	}
	if status.UPID != upid {
		return TaskStatus{}, ErrInvalidResponse
	}
	return status, nil
}

// WaitForTask polls the task every interval until it finishes, a read fails
// or ctx ends. With an error it returns the last status it did read, so the
// caller knows whether the task was seen running; on interruption the error
// wraps ErrTaskWaitInterrupted and the context's error.
func (c *Client) WaitForTask(ctx context.Context, token []byte, upid string, interval time.Duration) (TaskStatus, error) {
	if interval <= 0 || interval > maximumWaitTime {
		return TaskStatus{}, fmt.Errorf("%w: poll interval must be positive and at most 24 hours", ErrInvalidRequest)
	}
	var last TaskStatus
	for {
		status, err := c.TaskStatus(ctx, token, upid)
		if err != nil {
			return last, err
		}
		if status.Finished() {
			return status, nil
		}
		last = status
		if err := sleep(ctx, interval); err != nil {
			return status, err
		}
	}
}

func sleep(ctx context.Context, interval time.Duration) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrTaskWaitInterrupted, ctx.Err())
	case <-timer.C:
		return nil
	}
}
