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

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
	"github.com/amibamae/gameserver-controller/internal/workflow"
)

const recoveryUsage = "usage: controller-setup recovery {show|resume} [options]"

var errInvalidRecoveryCommand = errors.New("invalid command")

type recoveryOptions struct {
	databasePath, operationID               string
	stepID, operator, evidence, executionID string
}

func (o *recoveryOptions) parse(operation string, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("controller-setup recovery "+operation, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&o.databasePath, "database", "", "existing configured bbolt database; stop the controller first")
	flags.StringVar(&o.operationID, "operation", "", "held server.provision operation")
	flags.StringVar(&o.stepID, "step", "", "step the operation is held at, as confirmation")
	flags.StringVar(&o.operator, "operator", "", "name of the person deciding")
	flags.StringVar(&o.evidence, "evidence", "", "what that person checked and found")
	flags.StringVar(&o.executionID, "execution-id", "", "provider's ID of the interrupted bootstrap or restore execution")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(o.databasePath) == "" {
		return errors.New("--database must name the existing controller database")
	}
	return nil
}

func (o recoveryOptions) validate(operation string) error {
	decision := []string{o.stepID, o.operator, o.evidence}
	switch operation {
	case "show":
		if o.operationID == "" || slices.ContainsFunc(append(decision, o.executionID), func(value string) bool { return value != "" }) {
			return errors.New("show accepts only --database and --operation")
		}
		return nil
	case "resume":
		if o.operationID == "" || slices.ContainsFunc(decision, func(value string) bool { return strings.TrimSpace(value) == "" }) {
			return errors.New("resume requires --operation, --step, --operator and --evidence")
		}
		return nil
	}
	return errInvalidRecoveryCommand
}

// printRecoveryUsage writes help text. A failed write to stderr is not
// actionable, and the command still returns its own error.
func printRecoveryUsage(stderr io.Writer) { _, _ = fmt.Fprintln(stderr, recoveryUsage) }

func runRecoveryCommand(args []string, stdout, stderr io.Writer, isRoot bool, uid int) error {
	if len(args) == 0 {
		printRecoveryUsage(stderr)
		return errInvalidRecoveryCommand
	}
	var o recoveryOptions
	if err := o.parse(args[0], args[1:], stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := o.validate(args[0]); err != nil {
		if errors.Is(err, errInvalidRecoveryCommand) {
			printRecoveryUsage(stderr)
		}
		return err
	}
	if !isRoot {
		return errors.New("operation recovery requires local administrator privileges")
	}
	if err := requireExistingDatabase(o.databasePath); err != nil {
		return err
	}
	db, err := store.OpenBolt(filepath.Clean(o.databasePath))
	if err != nil {
		return err
	}
	// The close error is reported too: an unclean close can lose the write.
	return errors.Join(o.execute(args[0], db, stdout, uid), db.Close())
}

func (o recoveryOptions) execute(operation string, db *store.BoltStore, stdout io.Writer, uid int) error {
	if operation == "show" {
		return o.show(db, stdout)
	}
	return o.resume(db, stdout, uid, time.Now())
}

func (o recoveryOptions) resume(db workflow.OperatorResumeStore, stdout io.Writer, uid int, now time.Time) error {
	record, err := workflow.RecordOperatorResume(db, workflow.OperatorResume{OperationID: o.operationID, StepID: o.stepID,
		Operator: fmt.Sprintf("%s (uid %d)", o.operator, uid), Evidence: o.evidence, ExecutionID: o.executionID}, now)
	if err != nil {
		return err
	}
	return writeJSON(stdout, record)
}

// heldOperationOutput is what an operator needs to find the interrupted call
// at the provider before deciding.
type heldOperationOutput struct {
	OperationID   string                        `json:"operation_id"`
	OperationType string                        `json:"operation_type"`
	Status        protocolstate.OperationStatus `json:"status"`
	ServerID      string                        `json:"server_id"`
	EnvironmentID string                        `json:"environment_id"`
	UpdatedAt     time.Time                     `json:"updated_at"`
	Deadline      *time.Time                    `json:"deadline,omitempty"`
	Error         json.RawMessage               `json:"error,omitempty"`
	HeldStep      *heldStepOutput               `json:"held_step,omitempty"`
	Capacity      *heldCapacityOutput           `json:"capacity,omitempty"`
	Decisions     []store.OperatorResumeRecord  `json:"decisions"`
}

type heldStepOutput struct {
	StepID               string                   `json:"step_id"`
	CapabilityName       string                   `json:"capability_name"`
	Status               protocolstate.StepStatus `json:"status"`
	Attempt              int                      `json:"attempt"`
	ExternalOperationRef json.RawMessage          `json:"external_operation_ref,omitempty"`
}

type heldCapacityOutput struct {
	State              store.CapacityState `json:"state"`
	ResourceKey        string              `json:"resource_key"`
	ProviderInstanceID string              `json:"provider_instance_id,omitempty"`
}

// recoveryReader is the store surface show needs.
type recoveryReader interface {
	GetOperation(string) (store.StoredOperation, error)
	GetCapacityReservation(string) (store.CapacityReservation, error)
	ListOperatorResumes(string) ([]store.OperatorResumeRecord, error)
}

func (o recoveryOptions) show(db recoveryReader, stdout io.Writer) error {
	stored, err := db.GetOperation(o.operationID)
	if err != nil {
		return err
	}
	operation := stored.Record
	decisions, err := db.ListOperatorResumes(operation.OperationID)
	if err != nil {
		return err
	}
	capacity, err := heldCapacity(db, operation.OperationID)
	if err != nil {
		return err
	}
	return writeJSON(stdout, heldOperationOutput{OperationID: operation.OperationID, OperationType: operation.OperationType,
		Status: operation.Status, ServerID: operation.Target.ServerID, EnvironmentID: operation.Target.EnvironmentID,
		UpdatedAt: operation.UpdatedAt, Deadline: operation.Deadline, Error: operation.Error,
		HeldStep: heldStep(operation), Capacity: capacity, Decisions: decisions})
}

func heldStep(operation store.OperationRecord) *heldStepOutput {
	if operation.Status != protocolstate.OperationNeedsOperator {
		return nil
	}
	step, ok := workflow.HeldStep(operation)
	if !ok {
		return nil
	}
	return &heldStepOutput{StepID: step.StepID, CapabilityName: step.CapabilityName, Status: step.Status,
		Attempt: step.Attempt, ExternalOperationRef: step.ExternalOperationRef}
}

// heldCapacity is nil when the operation has not reserved a VM slot.
func heldCapacity(db recoveryReader, operationID string) (*heldCapacityOutput, error) {
	reservation, err := db.GetCapacityReservation(operationID)
	if errors.Is(err, store.ErrCapacityNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &heldCapacityOutput{State: reservation.State, ResourceKey: reservation.ResourceKey,
		ProviderInstanceID: reservation.ProviderInstanceID}, nil
}
