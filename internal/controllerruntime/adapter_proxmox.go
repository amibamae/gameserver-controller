package controllerruntime

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/cloudflaredns"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/integrationmonitor"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

// Proxmox hosting adapter implementation.

const (
	proxmoxProviderID = "proxmox"
)

type ProxmoxSettings struct {
	EnvironmentID string `yaml:"environment_id"`
	Node          string `yaml:"node"` // Primary node for API operations
	TokenSecret   string `yaml:"token_secret"` // systemd credential reference
	TokenName     string `yaml:"token_name"`   // Name of the API token to create
}

func (p *ProxmoxSettings) BoundEnvironment() string { return p.EnvironmentID }

func (p *ProxmoxSettings) Validate(check config.SettingsCheck) {
	check.Require(check.KnownEnvironment(p.EnvironmentID), "environment_id must name a configured environment")
	check.Require(strings.TrimSpace(p.Node) != "", "node is required for API operations")
	check.Require(strings.TrimSpace(p.TokenSecret) != "", "token_secret reference is required")
	check.Require(strings.TrimSpace(p.TokenName) != "", "token_name is required")
}

func init() {
	registerAdapter(config.Implementation{
		Name:       "proxmox",
		Category:   "hosting",
		Secrets:    []string{"api_token"},
		NewSettings: func() config.ImplementationSettings { return &ProxmoxSettings{} },
	}, adapterBuilder{
		check: func(b adapterBuild) error {
			_, err := buildProxmox(b.value, b.profile, b.protocolVersion, unavailableCredentials{})
			return err
		},
		build: func(b adapterBuild) (builtAdapter, error) {
			credentials, err := b.credentials()
			if err != nil {
				return builtAdapter{}, err
			}

			parts, err := buildProxmox(b.value, b.profile, b.protocolVersion, credentials)
			if err != nil {
				return builtAdapter{}, err
			}

			v, _ := config.SettingsOf[*ProxmoxSettings](b.profile)

			// Verify the node is reachable by listing instances
			testStatus, err := parts.client.GetNodeInfo(b.ctx)
			initial := integrationmonitor.Up
			if err != nil {
				initial = integrationmonitor.Unreachable
			}

			return builtAdapter{
				implementation: &ProxyHost{}, // Use existing proxy host implementation
				monitor: &integrationmonitor.Target{
					Subject: integrationmonitor.Subject{
						AdapterID:      b.profile.ID,
						EnvironmentID:  v.EnvironmentID,
						ResourceKind:   "instance",
						ExternalID:     fmt.Sprintf("proxmox-%s", v.Node),
					},
					Probe:   parts.healthCheck,
					Initial: initial,
				}, nil
			}
		},
	})
}

// proxmoxAdapter is the built Proxmox hosting adapter.
type proxmoxAdapter struct {
	client    *proxmoxapi.Client
	settings  *ProxmoxSettings
	healthCheck func(ctx context.Context) integrationmonitor.Result
}

func buildProxmox(value config.Config, profile config.AdapterProfile, protocolVersion string, credentials credentialResolver) (*proxmoxAdapter, error) {
	v, ok := config.SettingsOf[*ProxmoxSettings](profile)
	if !ok {
		return nil, fmt.Errorf("proxmox settings are missing")
	}

	client, err := proxmoxapi.NewClient(nil, "https://"+v.Node+":8006", "")
	if err != nil {
		return nil, fmt.Errorf("invalid Proxmox URL: %w", err)
	}

	// Get the authentication token from credentials
	token, _ := credentials.WithCredential(v.TokenSecret, func(tokenBytes []byte) error {
		client.token = string(tokenBytes)
		return nil
	})

	// Validate that we can query the cluster
	nodes, err := client.GetNodeInfo(context.Background())
	if err != nil {
		return nil, fmt.Errorf("cannot connect to Proxmox cluster: %w", err)
	}

	if len(nodes) == 0 {
		return nil, errors.New("no nodes found in Proxmox cluster")
	}

	// Create health check function
	healthCheck := func(ctx context.Context) integrationmonitor.Result {
		nodes, err := client.GetNodeInfo(ctx)
		switch {
		case err == nil:
			if len(nodes) > 0 {
				return integrationmonitor.Up
			}
			return integrationmonitor.Down
		case errors.Is(err, proxmoxapi.ErrAuthentication):
			return integrationmonitor.IdentityMismatch
		default:
			return integrationmonitor.Unreachable
		}
	}

	return &proxmoxAdapter{client: client, settings: v, healthCheck: healthCheck}, nil
}

// Inspect retrieves the current state of a Proxmox instance.
func (pa *proxmoxAdapter) Inspect(ctx context.Context, instanceRef cloudflaredns.ResourceRef) (*types.Instance, error) {
	// Validate ownership - only inspect instances owned by this adapter/environment
	if instanceRef.AdapterID != proxmoxProviderID || instanceRef.ResourceKind != "instance" || instanceRef.EnvironmentID != pa.settings.EnvironmentID {
		return nil, fmt.Errorf("%w: invalid instance reference for Proxmox adapter", ErrUnauthorized)
	}

	vmID, err := strconv.Atoi(instanceRef.ExternalID)
	if err != nil {
		return nil, fmt.Errorf("invalid VM ID: %w", err)
	}

	instanceData, err := pa.client.GetInstance(ctx, pa.settings.Node, vmID)
	if err != nil {
		return nil, err
	}

	// Map Proxmox instance to types.Instance format
	instance := &types.Instance{
		AdapterID:     proxmoxProviderID,
		EnvironmentID: pa.settings.EnvironmentID,
		ResourceKind:  "instance",
		ExternalID:    fmt.Sprintf("%d", vmID),
		Name:          instanceData.Name,
		Status:        instanceData.Status,
	}

	return instance, nil
}

// Start starts a Proxmox instance.
func (pa *proxmoxAdapter) Start(ctx context.Context, instance cloudflaredns.ResourceRef) (*TaskResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmID, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.StartInstance(ctx, pa.settings.Node, vmID)
	if err != nil {
		return nil, err
	}

	// Wait for completion (non-blocking in implementation)
	<-time.After(500 * time.Millisecond)

	if status.Status == "OK" || strings.Contains(status.ExitReply, "ok") {
		return &TaskResult{
			Completed:   true,
			ObservedAt:  time.Now(),
			InstanceRef: instance,
			State:       "active",
		}, nil
	}

	return nil, fmt.Errorf("start command completed with unknown status: %s", status.ExitReply)
}

// Stop stops a Proxmox instance.
func (pa *proxmoxAdapter) Stop(ctx context.Context, instance cloudflaredns.ResourceRef, timeout int) (*TaskResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmID, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.StopInstance(ctx, pa.settings.Node, vmID, timeout)
	if err != nil {
		return nil, err
	}

	<-time.After(500 * time.Millisecond)

	if status.Status == "OK" || strings.Contains(status.ExitReply, "ok") {
		return &TaskResult{
			Completed:   true,
			ObservedAt:  time.Now(),
			InstanceRef: instance,
			State:       "stopped",
		}, nil
	}

	return nil, fmt.Errorf("stop command completed with unknown status: %s", status.ExitReply)
}

// Destroy destroys a Proxmox instance.
func (pa *proxmoxAdapter) Destroy(ctx context.Context, instance cloudflaredns.ResourceRef, force bool) (*TaskResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmID, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.DestroyInstance(ctx, pa.settings.Node, vmID, force)
	if err != nil {
		return nil, err
	}

	<-time.After(500 * time.Millisecond)

	if status.Status == "OK" || strings.Contains(status.ExitReply, "ok") {
		return &TaskResult{
			Completed:   true,
			ObservedAt:  time.Now(),
			InstanceRef: instance,
			State:       "destroyed",
		}, nil
	}

	return nil, fmt.Errorf("destroy command completed with unknown status: %s", status.ExitReply)
}

// Reboot reboots a Proxmox instance.
func (pa *proxmoxAdapter) Reboot(ctx context.Context, instance cloudflaredns.ResourceRef, timeout int) (*TaskResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmID, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.Reboot(ctx, pa.settings.Node, vmID, timeout)
	if err != nil {
		return nil, err
	}

	<-time.After(500 * time.Millisecond)

	if status.Status == "OK" || strings.Contains(status.ExitReply, "ok") {
		return &TaskResult{
			Completed:   true,
			ObservedAt:  time.Now(),
			InstanceRef: instance,
			State:       "running",
		}, nil
	}

	return nil, fmt.Errorf("reboot command completed with unknown status: %s", status.ExitReply)
}

// ListInstances lists all instances on a Proxmox node.
func (pa *proxmoxAdapter) ListInstances(ctx context.Context, instanceRef cloudflaredns.ResourceRef) ([]cloudflaredns.ResourceRef, error) {
	if instanceRef.AdapterID != proxmoxProviderID || instanceRef.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	// List all instances on the node (or filter by tag if provided)
	instances, err := pa.client.ListInstancesByTag(ctx, pa.settings.Node, instanceRef.ExternalID) // Use external ID as optional tag
	if err != nil {
		return nil, fmt.Errorf("failed to list instances: %w", err)
	}

	var refs []cloudflaredns.ResourceRef
	for _, inst := range instances {
		if inst.VmID > 0 {
			refs = append(refs, cloudflaredns.ResourceRef{
				AdapterID:     proxmoxProviderID,
				EnvironmentID: pa.settings.EnvironmentID,
				ResourceKind:  "instance",
				ExternalID:    fmt.Sprintf("%d", inst.VmID),
			})
		}
	}

	return refs, nil
}

// HealthCheck returns the health status of the Proxmox cluster.
func (pa *proxmoxAdapter) HealthCheck(ctx context.Context) integrationmonitor.Result {
	return pa.healthCheck(ctx)
}
