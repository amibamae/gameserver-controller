package velocityproxy

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"time"
)

// CheckWakeBridge limits local-port publication to a colocated proxy. General
// bridge API clients retain their own off-host mutual TLS rules.
func (b *HTTPBridge) CheckWakeBridge(ctx context.Context) error {
	ip, err := netip.ParseAddr(b.base.Hostname())
	if err != nil || !ip.IsLoopback() || ip.Zone() != "" {
		return errors.New("Velocity wake requires a numeric loopback bridge")
	}
	return b.CheckInfo(ctx)
}

// PendingWake is a hint from the authenticated local bridge, never inventory
// or proof of acceptance. Older plugins have no pending operation.
func (b *HTTPBridge) PendingWake(ctx context.Context, backend string) (string, error) {
	path, err := b.backendPath(backend, "")
	if err != nil {
		return "", err
	}
	var state struct {
		bridgeBackend
		Pending string `json:"pending_wake_operation"`
	}
	if _, err = b.do(ctx, http.MethodGet, path, nil, &state); err != nil {
		return "", err
	}
	observed, err := b.observation(backend, state.bridgeBackend)
	if err != nil {
		return "", err
	}
	empty := observed.Registration == Unregistered && !state.Routable && state.InstanceRef == nil && state.Address == nil
	if state.Pending != "" && !empty {
		return "", errBridgeResponse
	}
	return state.Pending, nil
}

// CurrentFor requires a fresh observation for this exact instance.
func (r ReadinessAssertion) CurrentFor(t BackendTarget, now time.Time) bool {
	return readinessBound(r, t.ServerID, t.EnvironmentID, t.InstanceRef) && validReadinessWindow(r) &&
		!r.ObservedAt.After(now) && r.ExpiresAt.After(now)
}
