package proxmoxapi

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
)

// taskListLimit bounds one task list. Proxmox lists running tasks first and
// then the newest finished ones, so a new task is never cut off by old ones.
const taskListLimit = 50

// Task types of the guest power mutations this client sends.
const (
	TaskTypeStart    = "qmstart"
	TaskTypeShutdown = "qmshutdown"
)

// GuestTask is one entry of a guest's task list.
type GuestTask struct {
	UPID string
	// User started the task; for an API token it is USER@REALM!TOKENID.
	User    string
	Running bool
}

// ListGuestTasks returns the guest's running and recent tasks of one type,
// from GET /nodes/{node}/tasks. Proxmox adds a task to this list before it
// answers the request that started it, so the list can recover a task whose
// reply was lost. A token without Sys.Audit on the node sees only the tasks it
// started itself. An entry for another guest or type makes the whole response
// invalid.
func (c *Client) ListGuestTasks(ctx context.Context, token []byte, ref GuestRef, taskType string) ([]GuestTask, error) {
	if err := ref.validate(); err != nil {
		return nil, err
	}
	if taskType != TaskTypeStart && taskType != TaskTypeShutdown {
		return nil, fmt.Errorf("%w: unsupported task type", ErrInvalidRequest)
	}
	entries, err := queryData[[]taskEntry](ctx, c, token, "nodes/"+ref.Node+"/tasks", url.Values{
		"source": {"all"}, "vmid": {strconv.Itoa(ref.VMID)}, "typefilter": {taskType},
		"limit": {strconv.Itoa(taskListLimit)},
	})
	if err != nil {
		return nil, err
	}
	tasks := make([]GuestTask, 0, len(entries))
	for _, entry := range entries {
		if !IsGuestTask(entry.UPID, ref, taskType) {
			return nil, ErrInvalidResponse
		}
		tasks = append(tasks, GuestTask{UPID: entry.UPID, User: upidUser(entry.UPID), Running: entry.EndTime == 0})
	}
	return tasks, nil
}

// taskEntry holds the list fields the client uses. The user is taken from the
// UPID, because Proxmox strips the token ID from the user field here. A
// running task has no end time.
type taskEntry struct {
	UPID    string `json:"upid"`
	EndTime int64  `json:"endtime"`
}

// upidUser returns the user of a UPID that parseUPID accepted.
func upidUser(upid string) string {
	return upidPattern.FindStringSubmatch(upid)[5]
}

// IsGuestTask reports whether upid is a well-formed ID of a task of this type
// for exactly this guest.
func IsGuestTask(upid string, ref GuestRef, taskType string) bool {
	parts, ok := parseUPID(upid)
	return ok && parts == upidParts{node: ref.Node, taskType: taskType, id: strconv.Itoa(ref.VMID)}
}
