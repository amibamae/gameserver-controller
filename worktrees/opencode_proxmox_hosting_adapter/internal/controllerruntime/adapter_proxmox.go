package controllerruntime

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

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
				implementation: parts.adapter,
				monitor: &integrationmonitor.Target{
					Subject: integrationmonitor.Subject{
						AdapterID:      b.profile.ID,
						EnvironmentID:  v.EnvironmentID,
						ResourceKind:   "instance",
						ExternalID:     fmt.Sprintf("proxmox-%s", v.Node),
					},
					Probe:   parts.healthCheck,
					Initial: initial,
				}}, nil
		},
	})
}

// proxmoxAdapter is the built Proxmox hosting adapter.
type proxmoxAdapter struct {
	client *proxmoxapi.Client
	settings *ProxmoxSettings
}

func buildProxmox(value config.Config, profile config.AdapterProfile, protocolVersion string, credentials credentialResolver) (*proxmoxAdapter, error) {
	v, ok := config.SettingsOf[*ProxmoxSettings](profile)
	if !ok {
		return nil, fmt.Errorf("proxmox settings are missing")
	}

	client, err := proxmoxapi.NewClient(nil, "https://"+v.Node+":8006", "")
	if err != nil {
		return nil, err
	}

	// Get the authentication token from credentials
	token, err := credentials.WithCredential(v.TokenSecret, func(tokenBytes []byte) error {
		client.token = string(tokenBytes)
		return nil
	})
	if err != nil {
		return nil, err
	}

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

	return &proxmoxAdapter{client: client, settings: v}, nil
}

func (pa *proxmoxAdapter) Inspect(ctx context.Context, instanceRef ResourceRef) (*Instance, error) {
	if instanceRef.AdapterID != proxmoxProviderID || instanceRef.ResourceKind != "instance" || instanceRef.EnvironmentID != pa.settings.EnvironmentID {
		return nil, fmt.Errorf("invalid instance reference for Proxmox adapter")
	}

	vmid, err := strconv.Atoi(instanceRef.ExternalID)
	if err != nil {
		return nil, fmt.Errorf("invalid VM ID: %w", err)
	}

	configData, err := pa.client.GetVMConfig(ctx, pa.settings.Node, vmid)
	if err != nil {
		return nil, err
	}

	instance := &Instance{
		AdapterID:  pa.settings.EnvironmentID,
		EnvironmentID: instanceRef.EnvironmentID,
		ResourceKind: "instance",
		ExternalID:  instanceRef.ExternalID,
		State:       configData.VMState,
		Config:      configData,
	}

	return instance, nil
}

func (pa *proxmoxAdapter) Start(ctx context.Context, instance ResourceRef) (*TaskResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmid, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.StartInstance(ctx, pa.settings.Node, vmid)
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

func (pa *proxmoxAdapter) Stop(ctx context.Context, instance ResourceRef) (*TaskResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmid, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.StopInstance(ctx, pa.settings.Node, vmid, 300)
	if err != nil {
		return nil, err
	}

	// Wait for completion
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

func (pa *proxmoxAdapter) Reboot(ctx context.Context, instance ResourceRef) (*TaskResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmid, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.Reboot(ctx, pa.settings.Node, vmid, 300)
	if err != nil {
		return nil, err
	}

	// Wait for completion
	<-time.After(500 * time.Millisecond)

	return &TaskResult{
		Completed:   true,
		ObservedAt:  time.Now(),
		InstanceRef: instance,
		State:       "active",
	}, nil
}

func (pa *proxmoxAdapter) Destroy(ctx context.Context, instance ResourceRef) (*DestroyResult, error) {
	if instance.AdapterID != proxmoxProviderID || instance.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference")
	}

	vmid, _ := strconv.Atoi(instance.ExternalID)
	status, err := pa.client.DestroyInstance(ctx, pa.settings.Node, vmid, false)
	if err != nil {
		return nil, err
	}

	return &DestroyResult{
		Completed:   true,
		ObservedAt:  time.Now(),
		InstanceRef: instance,
	}, nil
}

func (pa *proxmoxAdapter) ListInstances(ctx context.Context, filter string) ([]InstanceReference, error) {
	nodes, err := pa.client.GetNodeInfo(ctx)
	if err != nil {
		return nil, err
	}

	var instances []InstanceReference
	for _, node := range nodes {
		vmList, err := pa.client.ListInstancesByTag(ctx, node.Node, "")
		if err != nil {
			continue // skip nodes with errors
		}

		for _, vm := range vmList {
			instanceRef := InstanceReference{
				AdapterID:  proxmoxProviderID,
				EnvironmentID: pa.settings.EnvironmentID,
				ResourceKind: "instance",
				ExternalID:  fmt.Sprintf("%d", vm.VmID),
			}

			if filter == "" || strings.Contains(filter, instanceRef.ExternalID) {
				instances = append(instances, instanceRef)
			}
		}
	}

	return instances, nil
}

// TaskResult represents the result of an asynchronous operation.
type TaskResult struct {
	Completed   bool
	ObservedAt  time.Time
	InstanceRef ResourceRef
	State       string
}

// DestroyResult represents the result of a destroy operation.
type DestroyResult struct {
	Completed   bool
	ObservedAt  time.Time
	InstanceRef ResourceRef
}

// Instance contains the normalized instance data.
type Instance struct {
	AdapterID     string           `json:"adapter_id"`
	EnvironmentID string           `json:"environment_id"`
	ResourceKind  string           `json:"resource_kind"`
	ExternalID    string           `json:"external_id"`
	State         string           `json:"state"`
	Network       *NetworkInfo     `json:"network,omitempty"`
	Config        *proxmoxapi.Instance `json:"config,omitempty"`
}

// NetworkInfo represents network information for an instance.
type NetworkInfo struct {
	IPv4 []string `json:"ipv4"`
	IPv6 []string `json:"ipv6"`
}

func (pa *proxmoxAdapter) InspectNetwork(ctx context.Context, instanceRef ResourceRef) (*NetworkInfo, error) {
	if instanceRef.AdapterID != proxmoxProviderID || instanceRef.ResourceKind != "instance" {
		return nil, fmt.Errorf("invalid instance reference for network inspection")
	}

	vmid, _ := strconv.Atoi(instanceRef.ExternalID)

	configData, err := pa.client.GetVMConfig(ctx, pa.settings.Node, vmid)
	if err != nil {
		return nil, err
	}

	// Extract network interfaces and their IPs
	networks := configData.Network
	var ipv4, ipv6 []string

	for _, net := range networks {
		if net.Address != "" && len(net.Address) > 0 {
			ip, err := netip.ParseAddr(net.Address)
			if err != nil {
				continue
			}
			if ip.Is4() {
				ipv4 = append(ipv4, ip.String())
			} else if ip.Is6() {
				ipv6 = append(ipv6, ip.String())
			}
		}
	}

	return &NetworkInfo{IPv4: ipv4, IPv6: ipv6}, nil
}

// InstanceReference is a reference to an instance in a hosting environment.
type InstanceReference struct {
	AdapterID     string `json:"adapter_id"`
	EnvironmentID string `json:"environment_id"`
	ResourceKind  string `json:"resource_kind"`
	ExternalID    string `json:"external_id"`
}
