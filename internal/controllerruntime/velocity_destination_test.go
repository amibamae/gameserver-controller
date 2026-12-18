package controllerruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
)

// The scripted inventory independently pins the replacement produced by the
// reference provider. Never copy the asserted VM ID from the management reply.
func replacementVM() velocityproxy.ResourceRef {
	return velocityproxy.ResourceRef{AdapterID: "hosting.reference", EnvironmentID: "staging", ResourceKind: "instance", ExternalID: "vm-reference-2"}
}

type syntheticBridgeKey string

func (k syntheticBridgeKey) WithCredential(_ string, use func([]byte) error) error {
	return use([]byte(k))
}

type wakeInventory func(string) (velocityproxy.ResourceRef, error)

func scriptedInventory(_ string) (velocityproxy.ResourceRef, error) {
	return replacementVM(), nil
}

type routePublisher struct {
	lookup  wakeInventory
	t       *testing.T
	next    http.Handler
	bridge  *velocityproxy.HTTPBridge
	target  velocityproxy.BackendTarget
	address string
	mode    string
}

func (v *lobbyRun) publisher(t *testing.T, next http.Handler, mode, address, key string, lookup wakeInventory) http.Handler {
	t.Helper()
	bridge, err := velocityproxy.NewHTTPBridge(velocityproxy.HTTPBridgeConfig{
		BaseURL: "http://" + address, TokenRef: "systemd-credential://bridge.token",
		ProxyInstanceID: "staging-proxy", Timeout: 2 * time.Second,
	}, syntheticBridgeKey(key), nil)
	if err != nil {
		t.Fatal(err)
	}
	target := velocityproxy.BackendTarget{
		ServerID: "reference-paper", EnvironmentID: "staging", BackendID: "survival",
	}
	p := &routePublisher{lookup: lookup, t: t, next: next, bridge: bridge, target: target, address: v.world.addr, mode: mode}
	switch mode {
	case "oldInstance":
		p.lookup = func(string) (velocityproxy.ResourceRef, error) {
			old := replacementVM()
			old.ExternalID = "vm-reference-1"
			return old, nil
		}
	case "wrongPort":
		p.address = v.other.addr
	case "swapDuringPing":
		v.world.onPing(func() {
			changed := target
			changed.InstanceRef = replacementVM()
			changed.InstanceRef.ExternalID = "vm-reference-1"
			if err := bridge.RegisterBackend(t.Context(), changed, v.world.addr); err != nil {
				t.Error("could not swap registration during ping", err)
			}
		})
	}
	return p
}

// Simulate the trusted controller-side publication after success, using the
// real authenticated bridge client. No production provider lookup is performed.
func (p *routePublisher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, operationPath) {
		p.next.ServeHTTP(w, r)
		return
	}
	out := httptest.NewRecorder()
	p.next.ServeHTTP(out, r)
	var op struct {
		Status string `json:"status"`
	}
	if out.Code == http.StatusOK && json.Unmarshal(out.Body.Bytes(), &op) == nil && op.Status == "succeeded" {
		p.publish(r.Context(), strings.TrimPrefix(r.URL.Path, operationPath))
	}
	for k, v := range out.Header() {
		w.Header()[k] = v
	}
	w.WriteHeader(out.Code)
	_, _ = w.Write(out.Body.Bytes())
}

func (p *routePublisher) publish(ctx context.Context, operationID string) {
	if p.mode == "unbound" {
		return
	}
	if p.mode == "wrongKey" {
		p.checkRefusal(ctx, 401)
		return
	}
	if p.mode == "wrongPort" {
		p.checkRefusal(ctx, 409)
		return
	}
	if err := p.bridge.CheckInfo(ctx); err != nil {
		p.t.Error("verify staging bridge", err)
		return
	}
	instance, err := p.lookup(operationID)
	if err != nil {
		p.t.Error("read replacement inventory", err)
		return
	}
	target := p.target
	target.InstanceRef = instance
	err = p.bridge.RegisterBackend(ctx, target, p.address)
	if err != nil {
		p.t.Error("publish staging identity", err)
		return
	}
	got, err := p.bridge.InspectBackend(ctx, p.target.BackendID)
	if err != nil {
		p.t.Error("inspect wake registration", err)
		return
	}
	if got.InstanceRef == nil || *got.InstanceRef != target.InstanceRef || got.Address != p.address || got.Routable {
		p.t.Error("expected exact, non-public wake registration")
	}
}

func (p *routePublisher) checkRefusal(ctx context.Context, status int) {
	target := p.target
	target.InstanceRef = replacementVM()
	err := p.bridge.RegisterBackend(ctx, target, p.address)
	if !errors.Is(err, velocityproxy.ErrNotAttempted) || !strings.Contains(err.Error(), fmt.Sprintf("status %d", status)) {
		p.t.Errorf("expected HTTP %d for %s, got %v", status, p.mode, err)
	}
}
