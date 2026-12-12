package controllerruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/credential"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/stagingattach"
	"github.com/amibamae/gameserver-controller/internal/store"
)

type StagingAttachmentRequest struct {
	ConfigPath   string
	ServerID     string
	Confirmation string
}

// StagingAttachmentResult is the local operator receipt. It contains no
// credential references or guest adapter diagnostics.
type StagingAttachmentResult struct {
	Status       string     `json:"status"`
	ServerID     string     `json:"server_id"`
	Environment  string     `json:"environment_id"`
	Endpoint     string     `json:"endpoint"`
	DatabasePath string     `json:"database_path"`
	Node         string     `json:"node"`
	VMID         int        `json:"vm_id"`
	VMName       string     `json:"vm_name"`
	UnitID       string     `json:"unit_id"`
	ReleaseID    string     `json:"release_id"`
	Confirmation string     `json:"confirmation,omitempty"`
	VerifiedAt   *time.Time `json:"verified_at,omitempty"`
}

type stagingAttachmentPlan struct {
	evidence store.StagingAttachment
	settings config.StagingAttachment
	adapters config.Config
	schemas  *schemaregistry.Registry
	pins     map[string]string
	dbPath   string
}

// RunStagingAttachment records verified attachment evidence in one isolated
// staging store. It never starts the controller runner or a network listener.
func RunStagingAttachment(ctx context.Context, value config.Config, request StagingAttachmentRequest, options Options) (StagingAttachmentResult, error) {
	plan, err := prepareStagingAttachment(value, request)
	if err != nil {
		return StagingAttachmentResult{}, err
	}
	return plan.run(ctx, request.Confirmation, options, stagingAttachmentChecks{
		proxmox: verifyStagingProxmox,
		guest:   verifyStagingGuest,
	})
}

func prepareStagingAttachment(value config.Config, request StagingAttachmentRequest) (stagingAttachmentPlan, error) {
	if request.ConfigPath == "" || request.ServerID == "" {
		return stagingAttachmentPlan{}, errors.New("staging attachment requires a config path and server ID")
	}
	if err := config.Validate(value); err != nil {
		return stagingAttachmentPlan{}, err
	}
	server, err := stagingAttachmentServer(value, request.ServerID)
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	configPath, err := filepath.Abs(request.ConfigPath)
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	adapters, err := stagingGuestAdapters(value, server, filepath.Dir(configPath))
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	return buildStagingAttachmentPlan(adapters, server, configPath)
}

func stagingAttachmentServer(value config.Config, id string) (config.ServerProfile, error) {
	var target config.ServerProfile
	for _, server := range value.Servers {
		if server.ID == id {
			target = server
			break
		}
	}
	if target.StagingAttachment == nil {
		return config.ServerProfile{}, errors.New("server has no staging attachment configured")
	}
	for _, server := range value.Servers {
		if server.EnvironmentID != target.EnvironmentID {
			return config.ServerProfile{}, errors.New("staging attachment requires a dedicated single-environment controller configuration")
		}
	}
	return target, nil
}

func stagingGuestAdapters(value config.Config, server config.ServerProfile, configDirectory string) (config.Config, error) {
	// A standalone attachment uses only two explicitly selected guest
	// adapters. Filtering prevents startup contacts with other providers.
	var selected []config.AdapterProfile
	for _, profile := range value.Adapters {
		if profile.ID == server.Adapters.Hosting && profile.Implementation != "" {
			return config.Config{}, errors.New("staging attachment requires a declared-only Proxmox hosting profile")
		}
		if profile.ID != server.Adapters.Execution && profile.ID != server.Adapters.Game {
			continue
		}
		observer, err := stagingGuestProfile(profile, configDirectory)
		if err != nil {
			return config.Config{}, err
		}
		selected = append(selected, observer)
	}
	if len(selected) != 2 {
		return config.Config{}, errors.New("staging attachment requires both execution and game process profiles")
	}
	value.Adapters = selected
	return value, nil
}

func stagingGuestProfile(profile config.AdapterProfile, configDirectory string) (config.AdapterProfile, error) {
	settings, ok := config.SettingsOf[*ProcessSettings](profile)
	if !ok || profile.Implementation != "process" || len(profile.SecretRefs) != 0 {
		return config.AdapterProfile{}, errors.New("staging attachment requires execution and game process profiles without credential references")
	}
	if settings.StreamSocketRoot != "" {
		return config.AdapterProfile{}, errors.New("staging guest observers cannot configure a stream socket root")
	}
	for _, entry := range settings.Env {
		name, _, _ := strings.Cut(entry, "=")
		if name == "CREDENTIALS_DIRECTORY" {
			return config.AdapterProfile{}, errors.New("staging guest observers cannot receive CREDENTIALS_DIRECTORY")
		}
	}
	stopTimeout, _ := time.ParseDuration(settings.StopTimeout) // Config validation has checked it.
	if stopTimeout > 5*time.Second {
		return config.AdapterProfile{}, errors.New("staging guest observer stop_timeout cannot exceed 5s")
	}
	observer := *settings
	if observer.StopTimeout == "" {
		observer.StopTimeout = "5s"
	}
	if observer.WorkingDirectory == "" {
		observer.WorkingDirectory = configDirectory
	}
	profile.Settings = &observer
	return profile, nil
}
func buildStagingAttachmentPlan(adapters config.Config, server config.ServerProfile, configPath string) (stagingAttachmentPlan, error) {
	settings := *server.StagingAttachment
	schemas, err := schemaregistry.Load()
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	manifest, err := loadReleaseManifest(adapters.Controller.ReleaseManifest, configPath, schemas)
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	description, err := referenceReleaseDescription(manifest, server.Adapters.Game, settings.ReleaseID)
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	pins, err := stagingArtifactPins(description)
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	dbPath, err := filepath.Abs(config.ResolveStateStorePath(configPath, adapters.Controller.StateStore.Path))
	if err != nil {
		return stagingAttachmentPlan{}, err
	}
	digest := sha256.Sum256(description)
	return stagingAttachmentPlan{
		settings: settings, adapters: adapters, schemas: schemas, pins: pins, dbPath: dbPath,
		evidence: store.StagingAttachment{
			ServerID: server.ID, EnvironmentID: server.EnvironmentID,
			Endpoint: settings.Endpoint, Node: settings.Node, VMID: settings.VMID, VMName: settings.VMName,
			HostingAdapterID: server.Adapters.Hosting, ExecutionAdapterID: server.Adapters.Execution,
			GameAdapterID: server.Adapters.Game, StorageProfile: server.Adapters.Storage,
			UnitID: settings.UnitID, ReleaseID: settings.ReleaseID,
			ReleaseDescriptionSHA256: hex.EncodeToString(digest[:]),
		},
	}, nil
}

func stagingArtifactPins(description []byte) (map[string]string, error) {
	var release struct {
		Artifacts []struct {
			ID       string `json:"artifact_id"`
			Checksum struct {
				Algorithm string `json:"algorithm"`
				Digest    string `json:"digest"`
			} `json:"checksum"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(description, &release); err != nil || len(release.Artifacts) == 0 {
		return nil, errors.New("staging attachment requires signed artifact checksums")
	}
	pins := make(map[string]string, len(release.Artifacts))
	for _, artifact := range release.Artifacts {
		decoded, err := hex.DecodeString(artifact.Checksum.Digest)
		if artifact.Checksum.Algorithm != "sha256" || err != nil || len(decoded) != sha256.Size {
			return nil, errors.New("staging attachment requires signed SHA-256 artifact checksums")
		}
		pins[artifact.ID] = strings.ToLower(artifact.Checksum.Digest)
	}
	return pins, nil
}

type stagingAttachmentChecks struct {
	proxmox func(context.Context, config.StagingAttachment, string) error
	guest   func(context.Context, stagingAttachmentPlan, Options) error
}

func (p stagingAttachmentPlan) run(ctx context.Context, confirmation string, options Options, checks stagingAttachmentChecks) (StagingAttachmentResult, error) {
	if ctx == nil || ctx.Err() != nil {
		return StagingAttachmentResult{}, errors.New("staging attachment context is unavailable")
	}
	result, err := p.preview()
	if err != nil || confirmation == "" {
		return result, err
	}
	if confirmation != result.Confirmation {
		return StagingAttachmentResult{}, errors.New("staging attachment confirmation does not match this preview")
	}
	obsCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	record, err := p.recordAttachment(obsCtx, options, checks)
	if err != nil {
		return StagingAttachmentResult{}, err
	}
	result.Status = "attached"
	result.Confirmation = ""
	result.VerifiedAt = &record.VerifiedAt
	return result, nil
}

func (p stagingAttachmentPlan) preview() (StagingAttachmentResult, error) {
	// Bind the confirmation to the exact configured identity, signed release
	// description, selected observer configuration, and local database path.
	confirmationInputs := struct {
		Evidence store.StagingAttachment
		Database string
		Settings config.StagingAttachment
		Adapters []config.AdapterProfile
	}{p.evidence, p.dbPath, p.settings, p.adapters.Adapters}
	encoded, err := json.Marshal(confirmationInputs)
	if err != nil {
		return StagingAttachmentResult{}, errors.New("cannot encode the staging attachment preview")
	}
	digest := sha256.Sum256(encoded)
	identity := p.evidence
	return StagingAttachmentResult{
		Status: "preview", ServerID: identity.ServerID, Environment: identity.EnvironmentID,
		Endpoint: identity.Endpoint, DatabasePath: p.dbPath,
		Node: identity.Node, VMID: identity.VMID, VMName: identity.VMName, UnitID: identity.UnitID,
		ReleaseID: identity.ReleaseID, Confirmation: "attach-staging:" + hex.EncodeToString(digest[:]),
	}, nil
}

func (p stagingAttachmentPlan) recordAttachment(ctx context.Context, options Options, checks stagingAttachmentChecks) (_ store.StagingAttachment, resultErr error) {
	db, err := store.OpenBoltForStagingAttachment(p.dbPath, p.evidence.EnvironmentID)
	if err != nil {
		return store.StagingAttachment{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	evidence := p.evidence
	evidence.VerifiedAt = time.Now().UTC()
	if err := db.CheckStagingAttachment(evidence); err != nil {
		return store.StagingAttachment{}, err
	}
	if err := checks.proxmox(ctx, p.settings, options.CredentialDirectory); err != nil {
		return store.StagingAttachment{}, err
	}
	if err := checks.guest(ctx, p, options); err != nil {
		return store.StagingAttachment{}, err
	}
	// The guest checks may take time. Read the same VM again before
	// recording historical evidence of the verified attachment.
	if err := checks.proxmox(ctx, p.settings, options.CredentialDirectory); err != nil {
		return store.StagingAttachment{}, err
	}
	if err := ctx.Err(); err != nil {
		return store.StagingAttachment{}, err
	}
	evidence.VerifiedAt = time.Now().UTC()
	return db.RecordStagingAttachment(evidence)
}

func verifyStagingProxmox(ctx context.Context, settings config.StagingAttachment, credentialDirectory string) error {
	resolver, err := credential.NewResolver(credentialDirectory)
	if err != nil {
		return errors.New("staging Proxmox credential directory is unavailable")
	}
	return stagingattach.VerifyProxmox(ctx, settings, resolver, nil)
}

func verifyStagingGuest(ctx context.Context, plan stagingAttachmentPlan, options Options) error {
	if err := Validate(plan.adapters); err != nil {
		return errors.New("staging guest process configuration is invalid")
	}
	return observeStagingGuest(ctx, plan, options)
}

func observeStagingGuest(ctx context.Context, plan stagingAttachmentPlan, options Options) error {
	registry, err := adapter.NewRegistry(plan.schemas)
	if err != nil {
		return err
	}
	runtime := &Runtime{
		Registry: registry, Schemas: plan.schemas, adapterEnvironments: make(map[string]string),
	}
	if err := runtime.registerAdapters(ctx, plan.adapters, options); err != nil {
		_ = runtime.Close()
		return errors.New("staging guest observers could not initialize")
	}
	evidence := plan.evidence
	verificationErr := stagingattach.VerifyGuest(ctx, registry, stagingattach.GuestPins{
		ServerID: evidence.ServerID, EnvironmentID: evidence.EnvironmentID,
		HostingAdapterID: evidence.HostingAdapterID, ExecutionAdapterID: evidence.ExecutionAdapterID, GameAdapterID: evidence.GameAdapterID,
		InstanceID: evidence.Node + "/" + strconv.Itoa(evidence.VMID), UnitID: evidence.UnitID,
		ReleaseID: evidence.ReleaseID, Artifacts: plan.pins,
	})
	closeErr := runtime.Close()
	if verificationErr != nil {
		return verificationErr
	}
	if closeErr != nil {
		return errors.New("staging guest observers could not close")
	}
	return nil
}
