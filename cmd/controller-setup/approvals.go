package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const approvalUsage = "usage: controller-setup approvals {grant|revoke|show|list} [options]"

var errInvalidApprovalCommand = errors.New("invalid command")

type approvalOptions struct {
	databasePath, action, environmentID, serverID, instanceID string
	backupID, backupProfile, approver, expiresIn              string
	approvalID, confirmApprovalID                             string
}

func (o *approvalOptions) parse(operation string, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("controller-setup approvals "+operation, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&o.databasePath, "database", "", "existing configured bbolt database")
	flags.StringVar(&o.action, "action", "", "server.destroy or server.restore")
	flags.StringVar(&o.environmentID, "environment", "", "environment of the logical server")
	flags.StringVar(&o.serverID, "server", "", "logical server identifier")
	flags.StringVar(&o.instanceID, "instance", "", "external ID of the server's current instance, as confirmation")
	flags.StringVar(&o.backupID, "backup", "", "verified backup the plan uses")
	flags.StringVar(&o.backupProfile, "backup-profile", "", "storage profile of the backup (server.destroy only)")
	flags.StringVar(&o.approver, "approver", "", "name of the person approving the plan")
	flags.StringVar(&o.expiresIn, "expires-in", "", "approval lifetime as a Go duration, at most 24h")
	flags.StringVar(&o.approvalID, "approval-id", "", "approval identifier to revoke or show")
	flags.StringVar(&o.confirmApprovalID, "confirm-approval-id", "", "repeat the exact approval identifier to confirm revocation")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(o.databasePath) == "" {
		return errors.New("--database must name the existing controller database")
	}
	return nil
}

func (o approvalOptions) grantFlagsSet() bool {
	return slices.ContainsFunc([]string{o.action, o.environmentID, o.serverID, o.instanceID,
		o.backupID, o.backupProfile, o.approver, o.expiresIn}, func(value string) bool { return value != "" })
}

func (o approvalOptions) validateGrant() error {
	if o.approvalID != "" || o.confirmApprovalID != "" {
		return errors.New("grant does not accept --approval-id or --confirm-approval-id")
	}
	if !o.grantIdentityComplete() || strings.TrimSpace(o.approver) == "" || o.expiresIn == "" {
		return errors.New("grant requires --action, --environment, --server, --instance, --backup, --approver and --expires-in")
	}
	return nil
}

func (o approvalOptions) grantIdentityComplete() bool {
	return !slices.Contains([]string{o.action, o.environmentID, o.serverID, o.instanceID, o.backupID}, "")
}

func (o approvalOptions) validateRevoke() error {
	if o.grantFlagsSet() {
		return errors.New("revoke accepts only --database, --approval-id and --confirm-approval-id")
	}
	if o.approvalID == "" || o.confirmApprovalID != o.approvalID {
		return errors.New("revoke requires --approval-id and --confirm-approval-id with the exact same identifier")
	}
	return nil
}

func (o approvalOptions) validateShow() error {
	if o.grantFlagsSet() || o.confirmApprovalID != "" || o.approvalID == "" {
		return errors.New("show accepts only --database and --approval-id")
	}
	return nil
}

func (o approvalOptions) validateList() error {
	if o.grantFlagsSet() || o.confirmApprovalID != "" || o.approvalID != "" {
		return errors.New("list accepts only --database")
	}
	return nil
}

func (o approvalOptions) validate(operation string) error {
	switch operation {
	case "grant":
		return o.validateGrant()
	case "revoke":
		return o.validateRevoke()
	case "show":
		return o.validateShow()
	case "list":
		return o.validateList()
	}
	return errInvalidApprovalCommand
}

// printApprovalUsage writes help text. A failed write to stderr is not
// actionable, and the command still returns its own error.
func printApprovalUsage(stderr io.Writer) { _, _ = fmt.Fprintln(stderr, approvalUsage) }

func runApprovalCommand(args []string, stdout, stderr io.Writer, isRoot bool, uid int) error {
	if len(args) == 0 {
		printApprovalUsage(stderr)
		return errInvalidApprovalCommand
	}
	var o approvalOptions
	if err := o.parse(args[0], args[1:], stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := o.validate(args[0]); err != nil {
		if errors.Is(err, errInvalidApprovalCommand) {
			printApprovalUsage(stderr)
		}
		return err
	}
	if !isRoot {
		return errors.New("approval administration requires local administrator privileges")
	}
	if err := requireExistingDatabase(o.databasePath); err != nil {
		return err
	}
	if args[0] == "list" {
		return listApprovals(o.databasePath, stdout, time.Now())
	}
	db, err := store.OpenBolt(filepath.Clean(o.databasePath))
	if err != nil {
		return err
	}
	// The close error is reported too: an unclean close can lose the write.
	return errors.Join(o.execute(args[0], db, stdout, uid), db.Close())
}

func (o approvalOptions) execute(operation string, db *store.BoltStore, stdout io.Writer, uid int) error {
	switch operation {
	case "grant":
		return o.grant(db, stdout, uid)
	case "revoke":
		if _, err := db.RevokeDestructiveApproval(o.approvalID, fmt.Sprintf("uid-%d", uid), time.Now()); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "Approval revoked.")
		return err
	default:
		record, err := db.GetDestructiveApproval(o.approvalID)
		if err != nil {
			return err
		}
		return writeJSON(stdout, record)
	}
}

// approvalGrantOutput shows the exact plan the approval binds, so the
// operator can compare it with what they meant to approve.
type approvalGrantOutput struct {
	ApprovalID       string          `json:"approval_id"`
	Action           string          `json:"action"`
	EnvironmentID    string          `json:"environment_id"`
	ServerID         string          `json:"server_id"`
	InstanceRef      json.RawMessage `json:"instance_ref"`
	BackupID         string          `json:"backup_id"`
	BackupProfile    string          `json:"backup_profile,omitempty"`
	DataGenerationID string          `json:"data_generation_id,omitempty"`
	PlanFingerprint  string          `json:"plan_fingerprint"`
	Approver         string          `json:"approver"`
	CreatedAt        time.Time       `json:"created_at"`
	ExpiresAt        time.Time       `json:"expires_at"`
}

// approvalGrantStore is the store surface grant needs: the current logical
// server and the approval records.
type approvalGrantStore interface {
	GetLogicalServer(string, string) (store.StoredLogicalServer, error)
	CreateDestructiveApproval(store.DestructiveApprovalRecord) error
	GetDestructiveApproval(string) (store.DestructiveApprovalRecord, error)
	BindDestructiveApproval(string, string, time.Time) (store.DestructiveApprovalRecord, error)
}

func (o approvalOptions) grant(db approvalGrantStore, stdout io.Writer, uid int) error {
	lifetime, err := time.ParseDuration(o.expiresIn)
	if err != nil {
		return errors.New("--expires-in must be a Go duration of at most 24h")
	}
	stored, err := db.GetLogicalServer(o.environmentID, o.serverID)
	if err != nil {
		return fmt.Errorf("load logical server %s in %s: %w", o.serverID, o.environmentID, err)
	}
	plan, err := o.plan(stored.Record)
	if err != nil {
		return err
	}
	manager, err := approval.NewManager(db)
	if err != nil {
		return err
	}
	record, err := manager.Grant(approval.Grant{Plan: plan, Approver: fmt.Sprintf("%s (uid %d)", o.approver, uid), Lifetime: lifetime})
	if err != nil {
		return err
	}
	return writeJSON(stdout, approvalGrantOutput{ApprovalID: record.ID, Action: record.Action, EnvironmentID: record.EnvironmentID,
		ServerID: record.ServerID, InstanceRef: plan.InstanceRef, BackupID: plan.BackupID, BackupProfile: plan.BackupProfile,
		DataGenerationID: record.DataGenerationID, PlanFingerprint: record.PlanFingerprint, Approver: record.Approver,
		CreatedAt: record.CreatedAt, ExpiresAt: record.ExpiresAt})
}

// plan builds the approved plan from the server as stored now. The operator
// must name the current instance's external ID, so an approval is never
// granted for an instance they did not see.
func (o approvalOptions) plan(server store.LogicalServer) (approval.Plan, error) {
	var instance struct {
		ExternalID string `json:"external_id"`
	}
	if len(server.InstanceRef) == 0 || json.Unmarshal(server.InstanceRef, &instance) != nil || instance.ExternalID == "" {
		return approval.Plan{}, errors.New("the logical server has no current instance to approve")
	}
	if instance.ExternalID != o.instanceID {
		return approval.Plan{}, fmt.Errorf("--instance %q does not match the server's current instance %q", o.instanceID, instance.ExternalID)
	}
	return approval.Plan{Action: o.action, ServerID: server.ServerID, EnvironmentID: server.EnvironmentID,
		InstanceRef: server.InstanceRef, BackupID: o.backupID, BackupProfile: o.backupProfile,
		DataGenerationID: server.DataGenerationID}, nil
}

func writeJSON(stdout io.Writer, value any) error {
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
