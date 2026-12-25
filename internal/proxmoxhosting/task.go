package proxmoxhosting

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// What one look at the pending request's task showed.
const (
	taskUnknown = iota
	taskRunning
	taskFailed
	taskSucceeded
	// taskMissing means Proxmox's task list was read and does not hold the
	// task: it never started, or it ended long ago.
	taskMissing
)

func taskOver(task int) bool {
	return task == taskFailed || task == taskSucceeded || task == taskMissing
}

// taskList is one reading of the guest's tasks of one type. requester is the
// token's user, which limits what an unprivileged token can see.
type taskList struct {
	requester string
	tasks     []proxmoxapi.GuestTask
}

func (a *Adapter) listTasks(ctx context.Context, action *powerAction) (taskList, error) {
	var list taskList
	err := a.withToken(func(token []byte) error {
		var err error
		if list.requester, err = proxmoxapi.TokenUser(token); err != nil {
			return err
		}
		list.tasks, err = a.client.ListGuestTasks(ctx, token, a.guest(), action.taskType)
		return err
	})
	return list, err
}

func (l taskList) ids() []string {
	ids := make([]string, 0, len(l.tasks))
	for _, task := range l.tasks {
		ids = append(ids, task.UPID)
	}
	return ids
}

func (l taskList) running() bool {
	return slices.ContainsFunc(l.tasks, func(task proxmoxapi.GuestTask) bool { return task.Running })
}

// provesMissing reports whether a task absent from the list is really over or
// was never started. Another token may not be shown it, and while any task of
// the type runs the answer is not clear enough.
func (l taskList) provesMissing(record store.InstancePowerRecord) bool {
	return l.requester == record.Requester && !l.running()
}

// checkTask reads the pending request's task. If its ID was lost, or it can
// no longer be read, Proxmox's task list decides.
func (a *Adapter) checkTask(ctx context.Context, wait bool) int {
	if a.pending.record.TaskID == "" {
		if found := a.findLostTask(ctx); found != taskRunning {
			return found
		}
	}
	if state := a.readTask(ctx, wait); state != taskUnknown {
		return state
	}
	return a.findKnownTask(ctx)
}

// findLostTask looks for the task of a request whose reply was lost, and
// saves its ID. It returns taskRunning if there is a task to read.
func (a *Adapter) findLostTask(ctx context.Context) int {
	list, err := a.listTasks(ctx, a.pending.action)
	if err != nil {
		return taskUnknown
	}
	upid, missing := lostTask(a.pending.record, list)
	if upid == "" {
		if missing {
			return taskMissing
		}
		return taskUnknown
	}
	// How long the task was missing says nothing about when it ended. Reset
	// this first: a save that reports an error may still have reached the disk.
	a.seen = evidence{generation: a.pending.record.Generation}
	record, err := a.powers.RecordInstancePowerTask(a.pending.record, upid)
	if err != nil {
		return taskUnknown
	}
	a.pending.record = record
	return taskRunning
}

// lostTask picks the one task that appeared after the request was saved and
// that the same token started. Another new task of the same user makes the
// answer ambiguous.
func lostTask(record store.InstancePowerRecord, list taskList) (upid string, missing bool) {
	var related []proxmoxapi.GuestTask
	for _, task := range list.tasks {
		if !slices.Contains(record.KnownTasks, task.UPID) && accountOf(task.User) == accountOf(record.Requester) {
			related = append(related, task)
		}
	}
	if len(related) == 0 {
		return "", list.provesMissing(record)
	}
	if len(related) > 1 || related[0].User != record.Requester {
		return "", false
	}
	return related[0].UPID, false
}

// accountOf strips the token ID from USER@REALM!TOKENID.
func accountOf(user string) string {
	account, _, _ := strings.Cut(user, "!")
	return account
}

// findKnownTask looks a task up in the list when its own status could not be
// read. Proxmox lists every running task first, so a task that is not listed
// has ended, if the token may see it.
func (a *Adapter) findKnownTask(ctx context.Context) int {
	record := a.pending.record
	list, err := a.listTasks(ctx, a.pending.action)
	if err != nil {
		return taskUnknown
	}
	if !slices.Contains(list.ids(), record.TaskID) && list.provesMissing(record) {
		return taskMissing
	}
	return taskUnknown
}

func (a *Adapter) readTask(ctx context.Context, wait bool) int {
	upid := a.pending.record.TaskID
	var status proxmoxapi.TaskStatus
	// A failed read leaves the last status that was read, if any.
	_ = a.withToken(func(token []byte) error {
		var err error
		if wait {
			status, err = a.waitForTask(ctx, token, upid)
		} else {
			status, err = a.client.TaskStatus(ctx, token, upid)
		}
		return err
	})
	if status.ID != strconv.Itoa(a.config.VMID) {
		return taskUnknown
	}
	return taskState(status)
}

func (a *Adapter) waitForTask(ctx context.Context, token []byte, upid string) (proxmoxapi.TaskStatus, error) {
	waitContext, cancel := context.WithTimeout(ctx, a.config.TaskWait)
	defer cancel()
	return a.client.WaitForTask(waitContext, token, upid, a.config.PollInterval)
}

func taskState(status proxmoxapi.TaskStatus) int {
	switch {
	case status.Succeeded():
		return taskSucceeded
	case status.Finished():
		return taskFailed
	case status.Status == "running":
		return taskRunning
	}
	return taskUnknown
}

// prepare reads what must be saved before action is sent: the token's user
// and the tasks that already exist. A task that still runs belongs to a
// request this controller has no record of, so nothing may be sent.
func (a *Adapter) prepare(ctx context.Context, action *powerAction, by origin) (store.InstancePowerIntent, error) {
	list, err := a.listTasks(ctx, action)
	if err != nil {
		return store.InstancePowerIntent{}, errors.New("the Proxmox guest's tasks could not be listed; no request was sent")
	}
	if list.running() {
		return store.InstancePowerIntent{}, errors.New("another " + action.name + " task of this Proxmox guest is still running; no request was sent")
	}
	return store.InstancePowerIntent{
		InstancePowerBinding: a.binding(), Action: action.name, OperationID: by.operationID, StepID: by.stepID,
		Requester: list.requester, KnownTasks: list.ids(),
	}, nil
}
