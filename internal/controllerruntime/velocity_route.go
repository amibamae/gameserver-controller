package controllerruntime

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
)

// VelocityRoute is an explicit, single-world staging binding. Lookup must
// return trusted, current provisioning inventory, never a guest-supplied pin.
type VelocityRoute struct {
	ServerID, HostingAdapterID, BackendID, BackupID string
	Bridge                                          *velocityproxy.HTTPBridge
	Lookup                                          func(context.Context, string) (VelocityGuest, error)
	TLS                                             velocityproxy.BridgeTLSCredentials
	Credentials                                     velocityproxy.CredentialResolver
}

type wakePublisher struct {
	VelocityRoute
	store   wakeStore
	address string
	mu      sync.RWMutex
	pinned  wakeProof
}

// ServeVelocityWake owns a pre-bound loopback socket beside Velocity. Cancel
// and wait for return before closing the runtime. No route starts by default.
func (r *Runtime) ServeVelocityWake(ctx context.Context, local *net.TCPListener, route VelocityRoute) error {
	if err := r.checkWakeRoute(route); err != nil {
		return err
	}
	w := wakePublisher{VelocityRoute: route, store: r.Store}
	return w.serve(ctx, local)
}

func (r *Runtime) checkWakeRoute(route VelocityRoute) error {
	if r.Store == nil {
		return errors.New("Velocity wake requires the durable controller store")
	}
	if r.referenceProfiles == nil {
		return errors.New("Velocity wake requires reference lifecycle profiles")
	}
	profile := r.referenceProfiles.servers[route.ServerID]
	if !profile.provisionsFromBackup() || profile.server.EnvironmentID != "staging" || profile.server.Adapters.Hosting != route.HostingAdapterID {
		return errors.New("Velocity wake requires the configured staging restore profile")
	}
	return nil
}

func (w *wakePublisher) serve(parent context.Context, local *net.TCPListener) error {
	if local == nil || !local.Addr().(*net.TCPAddr).IP.IsLoopback() {
		return errors.New("Velocity wake requires a loopback listener")
	}
	defer local.Close()
	pinned := w.ServerID != "" && w.BackupID != "" && w.BackendID != "" && w.HostingAdapterID != ""
	if w.Bridge == nil || w.Credentials == nil || w.Lookup == nil || !pinned {
		return errors.New("incomplete staging Velocity route")
	}
	w.address = local.Addr().String()
	ctx, cancel := context.WithCancel(parent)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	stop := context.AfterFunc(ctx, func() { local.Close() })
	defer stop()
	workers.Go(func() { w.watch(ctx) })
	return w.accept(ctx, local, &workers)
}

func (w *wakePublisher) accept(ctx context.Context, local *net.TCPListener, workers *sync.WaitGroup) error {
	slots := make(chan struct{}, 32)
	for {
		client, err := local.AcceptTCP()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			workers.Go(func() {
				defer func() { <-slots }()
				w.forward(ctx, client)
			})
		default:
			client.Close()
		}
	}
}

// The bridge reports demand only while an accepted wake lacks a registration.
// After an ambiguous PUT always inspect again, never replay it blindly.
func (w *wakePublisher) watch(ctx context.Context) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = w.publish(attempt)
			cancel()
		}
	}
}

func (w *wakePublisher) publish(ctx context.Context) error {
	if err := w.Bridge.CheckWakeBridge(ctx); err != nil {
		return err
	}
	id, err := w.Bridge.PendingWake(ctx, w.BackendID)
	if err != nil || id == "" {
		return err
	}
	proof, err := w.prove(ctx, id)
	if err != nil {
		return err
	}
	peer, err := w.open(ctx, proof)
	if err != nil {
		return err
	}
	peer.Close() // Authenticated preflight never opens a Paper connection.
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pinned.operation != "" && w.pinned != proof {
		return errors.New("Velocity listener is pinned to another guest")
	}
	pending, err := w.Bridge.PendingWake(ctx, w.BackendID)
	if err != nil || pending != id {
		return errors.New("Velocity wake changed before publication")
	}
	target := w.target(proof.guest.Instance)
	writeErr := w.Bridge.RegisterBackend(ctx, target, w.address)
	if !w.registered(ctx, proof) {
		return errors.Join(errors.New("Velocity wake registration unconfirmed"), writeErr)
	}
	w.pinned = proof
	return nil
}

func (w *wakePublisher) registered(ctx context.Context, proof wakeProof) bool {
	b, err := w.Bridge.InspectBackend(ctx, w.BackendID)
	private := err == nil && b.Registration == velocityproxy.Registered && !b.Routable
	return private && b.Address == w.address && b.InstanceRef != nil && *b.InstanceRef == proof.guest.Instance
}

// Re-read both authorities after the handshake. Never reuse a successful
// preflight connection or a ping connection for a player.
func (w *wakePublisher) open(ctx context.Context, proof wakeProof) (net.Conn, error) {
	peer, err := proof.guest.Peer.Open(ctx, w.TLS, w.Credentials)
	if err != nil {
		return nil, err
	}
	current, err := w.prove(ctx, proof.operation)
	if err != nil || current != proof || ctx.Err() != nil {
		peer.Close()
		return nil, errors.New("Velocity wake changed during private authentication")
	}
	return peer, nil
}

func (w *wakePublisher) forward(ctx context.Context, client net.Conn) {
	defer client.Close()
	w.mu.RLock()
	proof := w.pinned
	w.mu.RUnlock()
	if proof.operation == "" {
		return
	}
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if !w.registered(check, proof) {
		return
	}
	peer, err := w.open(check, proof)
	if err != nil {
		return
	}
	defer peer.Close()
	if !w.registered(check, proof) || check.Err() != nil {
		return
	}
	cancel()
	velocityproxy.ForwardPaper(ctx, client, peer)
}
