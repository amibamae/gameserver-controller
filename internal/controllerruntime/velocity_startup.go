package controllerruntime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/credential"
	"github.com/amibamae/gameserver-controller/internal/velocityproxy"
	"github.com/amibamae/gameserver-controller/internal/vultrhosting"
)

// VelocityWakeSettings opts one colocated staging proxy into private routing.
type VelocityWakeSettings struct {
	ServerID           string `yaml:"server_id"`
	BackendID          string `yaml:"backend_id"`
	BackupID           string `yaml:"backup_id"`
	InventoryAdapterID string `yaml:"inventory_adapter_id"`
	EnrollmentPath     string `yaml:"enrollment_path"`
	LocalPort          uint16 `yaml:"local_port"`
	RelayPort          uint16 `yaml:"relay_port"`
}

func (v *VelocitySettings) bridgeRefs(refs map[string]config.SecretReference) (map[string]config.SecretReference, error) {
	if v.Wake != nil {
		refs = maps.Clone(refs)
		for _, name := range []string{"wake_client_cert", "wake_client_key", "wake_guest_ca"} {
			if refs[name].SecretRef == "" {
				return nil, errors.New("Velocity wake requires wake_client_cert, wake_client_key and wake_guest_ca")
			}
			delete(refs, name)
		}
	}
	_, err := velocityBridgeTLSRefs(v.BridgeURL, refs)
	return refs, err
}

type wakeBinding struct {
	VelocityWakeSettings
	hosting   string
	inventory vultrhosting.Config
	tls       velocityproxy.BridgeTLSCredentials
}

func (v *VelocitySettings) wakeBinding(value config.Config, profile config.AdapterProfile) (wakeBinding, error) {
	origin, err := url.Parse(v.BridgeURL)
	if err != nil || !net.ParseIP(origin.Hostname()).IsLoopback() || v.EnvironmentID != "staging" {
		return wakeBinding{}, errors.New("Velocity wake requires a numeric loopback staging bridge")
	}
	w := v.Wake
	if !filepath.IsAbs(w.EnrollmentPath) || w.LocalPort == 0 || w.RelayPort == 0 {
		return wakeBinding{}, errors.New("Velocity wake requires an absolute enrollment path and both ports")
	}
	if strings.TrimSpace(w.BackendID) == "" || strings.TrimSpace(w.BackupID) == "" {
		return wakeBinding{}, errors.New("Velocity wake requires a backend and backup")
	}
	hosting, err := w.stagingHosting(value, profile.ID)
	if err != nil {
		return wakeBinding{}, err
	}
	inventory, err := w.inventoryProfile(value, hosting)
	if err != nil {
		return wakeBinding{}, err
	}
	refs := profile.SecretRefs
	seen := map[string]bool{inventory.APITokenRef: true}
	for _, ref := range refs {
		if seen[ref.SecretRef] {
			return wakeBinding{}, errors.New("Velocity wake and inventory credentials must be distinct")
		}
		seen[ref.SecretRef] = true
	}
	tls := velocityproxy.BridgeTLSCredentials{ClientCertRef: refs["wake_client_cert"].SecretRef,
		ClientKeyRef: refs["wake_client_key"].SecretRef, ServerCARef: refs["wake_guest_ca"].SecretRef}
	return wakeBinding{*w, hosting, inventory, tls}, nil
}

func (w *VelocityWakeSettings) stagingHosting(value config.Config, proxy string) (string, error) {
	isolated := false
	for _, env := range value.Environments {
		if env.ID == "staging" {
			isolated = env.Classification == "staging" && env.ProductionBackupAccess == "none"
		}
	}
	for _, server := range value.Servers {
		if server.Network != nil && server.Network.Proxy == proxy {
			return "", errors.New("Velocity wake requires a dedicated proxy adapter")
		}
	}
	for _, server := range value.Servers {
		if server.ID != w.ServerID || server.EnvironmentID != "staging" || !isolated {
			continue
		}
		return wakeHosting(server, proxy)
	}
	return "", errors.New("Velocity wake requires an isolated staging server")
}

func wakeHosting(server config.ServerProfile, proxy string) (string, error) {
	if server.Adapters.Integration != proxy || ProfileFromConfig(server).JoinMode != "none" || server.Lifecycle.IdleShutdown != "" {
		return "", errors.New("Velocity wake requires its own proxy binding without network routes or idle shutdown")
	}
	r := server.Lifecycle.Reference
	if r == nil || r.Provider != "vultr" || r.Restore == nil || !r.Restore.ProvisionFromBackup {
		return "", errors.New("Velocity wake requires staging Vultr provision from backup")
	}
	if r.CapacityLimit != 1 || r.CapacityGroupLimit != 1 || r.AllowDestroy {
		return "", errors.New("Velocity wake requires a single VM and disabled destroy")
	}
	return server.Adapters.Hosting, nil
}

func (w *VelocityWakeSettings) inventoryProfile(value config.Config, hosting string) (vultrhosting.Config, error) {
	var inventory vultrhosting.Config
	count := 0
	for _, p := range value.Adapters {
		if v, ok := config.SettingsOf[*VelocitySettings](p); ok && v.Wake != nil {
			count++
		}
		if p.ID == w.InventoryAdapterID && p.Implementation == "vultr" && p.ID != hosting {
			inventory = vultrConfig(p)
		}
	}
	if count != 1 || inventory.EnvironmentID != "staging" || inventory.APITokenRef == "" {
		return inventory, errors.New("Velocity requires one wake route with separate staging Vultr inventory")
	}
	return inventory, nil
}

// The inventory label is editable. Bind its unique active ID to an independently
// issued guest leaf and let wakePublisher compare it with the durable reservation.
func (b wakeBinding) lookup(inventory *vultrhosting.Adapter, creds credentialResolver) func(context.Context, string) (VelocityGuest, error) {
	return func(ctx context.Context, key string) (VelocityGuest, error) {
		id, err := inventory.ActiveInstanceID(ctx, key)
		if err != nil {
			return VelocityGuest{}, err
		}
		identity := "gsc://staging"
		for _, part := range []string{b.hosting, b.ServerID, b.BackupID, key, id} {
			identity += "/" + url.PathEscape(part)
		}
		peer, err := velocityproxy.EnrollPrivatePeer(b.EnrollmentPath, identity, b.RelayPort, b.tls.ServerCARef, creds)
		if err != nil {
			return VelocityGuest{}, err
		}
		ref := velocityproxy.ResourceRef{AdapterID: b.hosting, EnvironmentID: "staging", ResourceKind: "instance", ExternalID: id}
		return VelocityGuest{ResourceKey: key, Instance: ref, Peer: peer}, nil
	}
}

// StartVelocityWake is called only by the serving controller. Build, doctor
// and config validation must never bind the relay port or publish a route.
func (r *Runtime) StartVelocityWake(ctx context.Context, value config.Config, directory string, fail context.CancelCauseFunc) (func(), error) {
	for _, profile := range value.Adapters {
		v, ok := config.SettingsOf[*VelocitySettings](profile)
		if !ok || v.Wake == nil {
			continue
		}
		b, err := v.wakeBinding(value, profile)
		if err != nil {
			return nil, err
		}
		creds, err := credential.NewResolver(directory)
		if err != nil {
			return nil, err
		}
		route, err := b.route(value, profile, r.Schemas.ProtocolVersion(), creds)
		if err != nil {
			return nil, err
		}
		if err := r.checkWakeRoute(route); err != nil {
			return nil, err
		}
		publisher := &wakePublisher{VelocityRoute: route, store: r.Store}
		return publisher.start(ctx, b.LocalPort, fail)
	}
	return func() {}, nil
}

func (b wakeBinding) route(value config.Config, profile config.AdapterProfile, version string, creds credentialResolver) (VelocityRoute, error) {
	parts, err := buildVelocity(value, profile, version, creds)
	if err != nil {
		return VelocityRoute{}, err
	}
	if err := velocityproxy.ValidateRelayCredentials(b.tls, creds); err != nil {
		return VelocityRoute{}, err
	}
	if err := creds.WithCredential(b.inventory.APITokenRef, func([]byte) error { return nil }); err != nil {
		return VelocityRoute{}, errors.New("Velocity inventory credential unavailable")
	}
	inventory, err := vultrhosting.New(b.inventory, version, creds, nil)
	if err != nil {
		return VelocityRoute{}, err
	}
	return VelocityRoute{ServerID: b.ServerID, HostingAdapterID: b.hosting, BackupID: b.BackupID, BackendID: b.BackendID,
		Bridge: parts.bridge.inner, Lookup: b.lookup(inventory, creds), TLS: b.tls, Credentials: creds}, nil
}

func (w *wakePublisher) start(parent context.Context, port uint16, fail context.CancelCauseFunc) (func(), error) {
	local, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
	if err != nil {
		return nil, fmt.Errorf("bind private Velocity listener: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := w.serve(ctx, local); err != nil && ctx.Err() == nil {
			fail(fmt.Errorf("private Velocity listener: %w", err))
		}
	}()
	return func() { cancel(); <-done }, nil
}
