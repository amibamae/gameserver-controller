package stagingattach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/proxmoxapi"
)

type proxmoxCredentials interface {
	WithCredential(reference string, use func([]byte) error) error
}

// VerifyProxmox reads the configured VM's status over HTTPS and verifies its
// identity and eligibility for supervised staging attachment. A nil client
// uses system certificate trust.
func VerifyProxmox(ctx context.Context, settings config.StagingAttachment, credentials proxmoxCredentials, client *http.Client) error {
	if err := settings.Validate(); err != nil {
		return fmt.Errorf("staging attachment: %w", err)
	}
	if credentials == nil {
		return errors.New("staging Proxmox credential is unavailable")
	}
	proxmox, err := proxmoxapi.NewClient(settings.Endpoint, client)
	if err != nil {
		return errors.New("could not construct the staging Proxmox client")
	}
	ref := proxmoxapi.GuestRef{Node: settings.Node, VMID: settings.VMID}
	vm, err := readProxmoxStatus(ctx, proxmox, ref, settings.ProxmoxTokenRef, credentials)
	if err != nil {
		return err
	}
	return verifyProxmoxStatus(vm, settings.VMName)
}

func readProxmoxStatus(ctx context.Context, client *proxmoxapi.Client, ref proxmoxapi.GuestRef, tokenRef string, credentials proxmoxCredentials) (proxmoxapi.VM, error) {
	var vm proxmoxapi.VM
	var statusErr error
	credentialErr := credentials.WithCredential(tokenRef, func(token []byte) error {
		vm, statusErr = client.VMStatus(ctx, bytes.TrimSpace(token), ref)
		return statusErr
	})
	switch {
	case statusErr != nil:
		return proxmoxapi.VM{}, errors.New("could not verify staging Proxmox VM status")
	case credentialErr != nil || vm.VMID == 0:
		return proxmoxapi.VM{}, errors.New("staging Proxmox credential is unavailable")
	}
	return vm, nil
}

func verifyProxmoxStatus(vm proxmoxapi.VM, expectedName string) error {
	switch {
	case vm.Name != expectedName:
		return errors.New("staging Proxmox VM name does not match the configured name")
	case vm.Status != "running" || vm.QMPStatus != "running":
		return errors.New("staging Proxmox VM and QMP must both be running")
	case vm.Lock != "":
		return errors.New("staging Proxmox VM must be unlocked")
	case !vm.HasTag("gsc-staging"):
		return errors.New("staging Proxmox VM requires the gsc-staging tag")
	}
	return nil
}
