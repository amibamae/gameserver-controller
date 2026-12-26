package proxmoxapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	minimumVMID     = 100
	maximumVMID     = 999999999
	maximumWaitTime = 24 * time.Hour
)

// GuestRef identifies one QEMU guest exactly: the node that hosts it and its
// cluster-wide VMID.
type GuestRef struct {
	Node string
	VMID int
}

func (r GuestRef) validate() error {
	if !validNode(r.Node) {
		return fmt.Errorf("%w: invalid node name", ErrInvalidRequest)
	}
	if !validVMID(r.VMID) {
		return fmt.Errorf("%w: VMID must be between %d and %d", ErrInvalidRequest, minimumVMID, maximumVMID)
	}
	return nil
}

func (r GuestRef) path(suffix string) string {
	return "nodes/" + r.Node + "/qemu/" + strconv.Itoa(r.VMID) + suffix
}

func validVMID(vmid int) bool {
	return vmid >= minimumVMID && vmid <= maximumVMID
}

// VM holds the guest fields the controller uses, from GET
// /nodes/{node}/qemu or /nodes/{node}/qemu/{vmid}/status/current. Status is
// "running" or "stopped"; QMPStatus (status/current only) is the finer QEMU
// state such as "paused". Tags is Proxmox's ";"-separated tag list.
type VM struct {
	VMID      int    `json:"vmid"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	QMPStatus string `json:"qmpstatus,omitempty"`
	Lock      string `json:"lock,omitempty"`
	Tags      string `json:"tags,omitempty"`
	Uptime    int64  `json:"uptime,omitempty"`
	HA        HA     `json:"ha"`
}

// HA tells whether Proxmox's high-availability manager controls the guest
// (status/current only). It is 1 when it does. A power request to such a
// guest only queues a change for the manager.
type HA struct {
	Managed int `json:"managed"`
}

// HasTag reports whether the guest carries exactly the given tag. Proxmox
// returns tags separated by ";", and accepts "," or spaces on input.
func (v VM) HasTag(tag string) bool {
	if tag == "" {
		return false
	}
	for _, candidate := range strings.FieldsFunc(v.Tags, tagSeparator) {
		if candidate == tag {
			return true
		}
	}
	return false
}

func tagSeparator(r rune) bool {
	return r == ';' || r == ',' || r == ' '
}

// FilterVMsByTag returns the guests that carry exactly the given tag. The
// list endpoint has no server-side tag filter, so filtering happens here.
func FilterVMsByTag(vms []VM, tag string) []VM {
	var matches []VM
	for _, vm := range vms {
		if vm.HasTag(tag) {
			matches = append(matches, vm)
		}
	}
	return matches
}

// ListVMs returns the QEMU guests on one node. A guest with an out-of-range
// VMID makes the whole response invalid.
func (c *Client) ListVMs(ctx context.Context, token []byte, node string) ([]VM, error) {
	if !validNode(node) {
		return nil, fmt.Errorf("%w: invalid node name", ErrInvalidRequest)
	}
	vms, err := getData[[]VM](ctx, c, token, "nodes/"+node+"/qemu")
	if err != nil {
		return nil, err
	}
	for _, vm := range vms {
		if !validVMID(vm.VMID) {
			return nil, ErrInvalidResponse
		}
	}
	return vms, nil
}

// VMStatus reads one guest's current status. A response for a different
// VMID is invalid.
func (c *Client) VMStatus(ctx context.Context, token []byte, ref GuestRef) (VM, error) {
	if err := ref.validate(); err != nil {
		return VM{}, err
	}
	vm, err := getData[VM](ctx, c, token, ref.path("/status/current"))
	if err != nil {
		return VM{}, err
	}
	if vm.VMID != ref.VMID {
		return VM{}, ErrInvalidResponse
	}
	return vm, nil
}

// StartVM asks Proxmox to start the guest and returns the task UPID. It
// sends one POST and never retries it.
func (c *Client) StartVM(ctx context.Context, token []byte, ref GuestRef) (string, error) {
	return c.lifecycle(ctx, token, ref, powerCall{suffix: "/status/start", taskType: TaskTypeStart})
}

// ShutdownVM asks the guest OS to shut down within timeout and returns the
// task UPID. It never sets forceStop, so a guest that does not stop in time
// is left running for the caller to reconcile; it is not killed.
func (c *Client) ShutdownVM(ctx context.Context, token []byte, ref GuestRef, timeout time.Duration) (string, error) {
	form, err := timeoutForm(timeout)
	if err != nil {
		return "", err
	}
	return c.lifecycle(ctx, token, ref, powerCall{suffix: "/status/shutdown", taskType: TaskTypeShutdown, form: form})
}

// RebootVM asks the guest OS to reboot, waiting at most timeout for the
// shutdown half, and returns the task UPID.
func (c *Client) RebootVM(ctx context.Context, token []byte, ref GuestRef, timeout time.Duration) (string, error) {
	form, err := timeoutForm(timeout)
	if err != nil {
		return "", err
	}
	return c.lifecycle(ctx, token, ref, powerCall{suffix: "/status/reboot", taskType: "qmreboot", form: form})
}

func timeoutForm(timeout time.Duration) (url.Values, error) {
	if timeout < time.Second || timeout > maximumWaitTime {
		return nil, fmt.Errorf("%w: timeout must be between 1 second and 24 hours", ErrInvalidRequest)
	}
	return url.Values{"timeout": {strconv.Itoa(int(timeout / time.Second))}}, nil
}

// powerCall is one guest power mutation and the task type it starts.
type powerCall struct {
	suffix   string
	taskType string
	form     url.Values
}

// matches reports whether the task is this mutation of exactly this guest.
func (p powerCall) matches(task upidParts, ref GuestRef) bool {
	return task == upidParts{node: ref.Node, taskType: p.taskType, id: strconv.Itoa(ref.VMID)}
}

// lifecycle sends one guest power mutation. The returned UPID must name the
// guest's node, its VMID and the expected task type; anything else after
// dispatch is an unknown outcome.
func (c *Client) lifecycle(ctx context.Context, token []byte, ref GuestRef, power powerCall) (string, error) {
	if err := ref.validate(); err != nil {
		return "", err
	}
	form := power.form
	if form == nil {
		form = url.Values{}
	}
	body, err := c.do(ctx, token, call{method: http.MethodPost, path: ref.path(power.suffix), form: form, mutation: true})
	if err != nil {
		return "", err
	}
	upid, err := decodeData[string](body)
	if err != nil {
		return "", fmt.Errorf("%w: response has no valid task ID", ErrOutcomeUnknown)
	}
	task, ok := parseUPID(upid)
	if !ok || !power.matches(task, ref) {
		return "", fmt.Errorf("%w: response has no valid task ID", ErrOutcomeUnknown)
	}
	return upid, nil
}
