package adapterprocess

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// The first failure of a child allows an immediate relaunch, so that the
// failed call can be reconciled. Later consecutive failures wait for
// firstRelaunchDelay, doubled each time up to maxRelaunchDelay. A child that
// worked for maxRelaunchDelay ends the series.
const (
	firstRelaunchDelay = time.Second
	maxRelaunchDelay   = time.Minute
)

var (
	errPreviousChildRunning = errors.New("the previous adapter process has not exited")
	errDescriptorChanged    = fmt.Errorf("%w: the relaunched adapter reported a different descriptor than the registered one; restart the controller to register it", ErrProcessFailed)
)

// Process is a controller-side adapter.Implementation backed by a child
// process speaking jsonrpc-stdio-v1. Calls are serialized. A child that fails
// is not used again: a later call launches a new one, which must report the
// same descriptor. A call is sent to one child at most and is never resent.
type Process struct {
	schemas    *schemaregistry.Registry
	config     Config
	descriptor adapter.Descriptor
	now        func() time.Time

	lifetime context.Context // ends when Close is called
	end      context.CancelFunc

	// current is the latest launched child, also when its handshake failed.
	// It is replaced only while mu is held and after that child has exited.
	current atomic.Pointer[child]

	mu         sync.Mutex
	readySince time.Time // when the last usable child finished its handshake
	failures   int       // consecutive failures of children and launches
	retryAt    time.Time // no relaunch before this time
	refused    error     // set once a relaunched child reports another descriptor
}

// Start launches the adapter, negotiates the protocol version, and reads and
// checks its descriptor. The caller should then pass the Process to
// adapter.Registry.Register, which validates the descriptor against the schema.
func Start(ctx context.Context, schemas *schemaregistry.Registry, config Config) (*Process, error) {
	if schemas == nil || !filepath.IsAbs(config.Path) || config.ControllerID == "" || config.ControllerVersion == "" {
		return nil, errors.New("schema registry, absolute adapter path, and controller identity are required")
	}
	config.Args, config.Env = slices.Clone(config.Args), slices.Clone(config.Env)
	p := &Process{schemas: schemas, config: config, now: time.Now}
	p.lifetime, p.end = context.WithCancel(context.Background())
	first, err := p.launch(ctx)
	if err != nil {
		p.end()
		return nil, err
	}
	p.descriptor = first.descriptor
	return p, nil
}

// Descriptor returns the descriptor read during Start.
func (p *Process) Descriptor() adapter.Descriptor { return p.descriptor }

// Invoke sends one adapter.invoke request and waits for its response,
// relaunching a failed adapter first. Any transport failure marks the child
// failed; the registry then reports the call as possibly having side effects
// when the capability is mutating. A call refused before it was sent returns
// an adapter.InvocationError without possible side effects.
// Controller-provided stream endpoints must let Close interrupt outstanding
// reads and writes so a canceled invocation can release them.
func (p *Process) Invoke(ctx context.Context, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	usable, err := p.usableChild(ctx)
	if err != nil {
		return adapter.InvokeResponse{}, &adapter.InvocationError{MayHaveSideEffects: false, Cause: err}
	}
	response, err := usable.invoke(ctx, request)
	p.recordChildFailure(usable)
	return response, err
}

// Health asks the adapter for its health report, relaunching a failed adapter
// first.
func (p *Process) Health(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	usable, err := p.usableChild(ctx)
	if err != nil {
		return "", err
	}
	status, err := usable.health(ctx)
	p.recordChildFailure(usable)
	return status, err
}

// Close stops the adapter for good: it interrupts a relaunch in progress,
// waits for a call that was already sent, and refuses every later call. It
// closes the child's stdin and kills the child after the stop timeout.
func (p *Process) Close() error {
	p.end()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current.Load().close()
}

// Diagnostics returns the last few kilobytes the latest child wrote to stderr.
// A session that has selected byte streams disables this buffer. Adapters
// must redact stderr, and callers should still treat it as untrusted.
func (p *Process) Diagnostics() string { return p.current.Load().stderr.String() }

// usableChild returns the running child, or relaunches a failed one when its
// backoff has passed. An error means nothing was sent. The caller holds mu.
func (p *Process) usableChild(ctx context.Context) (*child, error) {
	if p.lifetime.Err() != nil {
		return nil, errProcessClosed
	}
	if p.refused != nil {
		return nil, p.refused
	}
	if err := ctx.Err(); err != nil {
		// The call expired while it waited for mu. Sending it would only fail
		// and cost the adapter a healthy child.
		return nil, fmt.Errorf("the call was not sent to the adapter process: %w", err)
	}
	current := p.current.Load()
	if current.failed == nil && current.hasExited() {
		current.markFailed(errors.New("the process exited between calls"))
		p.recordChildFailure(current)
	}
	if current.failed == nil {
		return current, nil
	}
	if p.now().Before(p.retryAt) {
		return nil, fmt.Errorf("%w: relaunch is delayed after %d consecutive failures; the call was not sent", ErrProcessFailed, p.failures)
	}
	return p.relaunch(ctx)
}

func (p *Process) relaunch(ctx context.Context) (*child, error) {
	next, err := p.launch(ctx)
	if p.lifetime.Err() != nil {
		return nil, errProcessClosed // Close stops the launched child, if any
	}
	if err != nil {
		p.delayRelaunch()
		return nil, fmt.Errorf("%w: relaunch failed: %v", ErrProcessFailed, err)
	}
	if !sameDescriptor(next.descriptor, p.descriptor) {
		next.markFailed(errDescriptorChanged)
		p.refused = errDescriptorChanged
		return nil, p.refused
	}
	return next, nil
}

// launch starts a child and completes its handshake within the start timeout,
// the caller's context, and the lifetime of p. The previous child must have
// exited first, so that two of them never run at the same time.
func (p *Process) launch(ctx context.Context) (*child, error) {
	startContext, cancel := context.WithTimeout(ctx, orDefault(p.config.StartTimeout))
	defer cancel()
	defer context.AfterFunc(p.lifetime, cancel)()
	if err := awaitExit(startContext, p.current.Load()); err != nil {
		return nil, err
	}
	// Close or the caller may have ended this while the previous child exited.
	// startContext follows Close with a delay, so ask lifetime itself as well.
	if p.lifetime.Err() != nil {
		return nil, errProcessClosed
	}
	if err := startContext.Err(); err != nil {
		return nil, err
	}
	next, err := launchChild(p.schemas, p.config)
	if err != nil {
		return nil, err
	}
	p.replaceCurrent(next)
	if err := next.handshake(startContext, p.config); err != nil {
		next.markFailed(err)
		return nil, err
	}
	p.readySince = p.now()
	return next, nil
}

// replaceCurrent makes next the latest child. It is the only place that does,
// so that no child can be used before its stream session refuses the transfer
// IDs of the earlier ones.
func (p *Process) replaceCurrent(next *child) {
	if previous := p.current.Load(); previous != nil {
		next.streams.refuseUsedBy(previous.streams)
	}
	p.current.Store(next)
}

func awaitExit(ctx context.Context, previous *child) error {
	if previous == nil {
		return nil
	}
	select {
	case <-previous.exited:
		return nil
	case <-ctx.Done():
		return errPreviousChildRunning
	}
}

// recordChildFailure schedules the relaunch if used has failed.
func (p *Process) recordChildFailure(used *child) {
	if used.failed == nil {
		return
	}
	if p.now().Sub(p.readySince) >= maxRelaunchDelay {
		p.failures = 0
	}
	p.delayRelaunch()
}

func (p *Process) delayRelaunch() {
	p.failures++
	p.retryAt = p.now().Add(relaunchDelay(p.failures))
}

// relaunchDelay returns the wait after the given number of consecutive failures.
func relaunchDelay(failures int) time.Duration {
	if failures <= 1 {
		return 0
	}
	delay := firstRelaunchDelay
	for range failures - 2 {
		delay = min(2*delay, maxRelaunchDelay)
		if delay == maxRelaunchDelay {
			break
		}
	}
	return delay
}
