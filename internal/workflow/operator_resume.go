package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

var (
	ErrResumeNotHeld       = errors.New("only a server.provision in needs_operator can be resumed")
	ErrResumeDeadline      = errors.New("the operation's deadline has passed, so resuming it would fail it and release its server lock")
	ErrResumeNoStep        = errors.New("the operation has no unfinished step to resume")
	ErrResumeNoProof       = errors.New("no read-only check can prove what this call did, so the operation stays held")
	ErrResumeNeedsID       = errors.New("this hold needs the execution ID of the interrupted call")
	ErrResumeUnusedID      = errors.New("an execution ID is accepted only for an interrupted bootstrap delivery or restore")
	ErrResumeConflictingID = errors.New("the execution ID conflicts with the reference recorded for this call")
	ErrResumeNotRecorded   = errors.New("no operator resume is recorded for this exact hold")
	ErrResumeOperator      = errors.New("the recorded resume names another operator")
)

// OperatorResumeSource reads the operators' recorded resume decisions.
type OperatorResumeSource interface {
	LatestOperatorResume(operationID string) (store.OperatorResumeRecord, error)
}

// OperatorResumeStore records a decision about a held operation.
type OperatorResumeStore interface {
	GetOperation(string) (store.StoredOperation, error)
	RecordOperatorResume(store.OperatorResumeRecord) (store.OperatorResumeRecord, error)
}

// OperatorResume is what an operator decides about one held provision.
type OperatorResume struct {
	OperationID string
	// StepID repeats the held step, as confirmation of what the operator saw.
	StepID   string
	Operator string
	Evidence string
	// ExecutionID is the external execution the interrupted call started. It
	// is required for, and only used by, a bootstrap delivery or a restore.
	ExecutionID string
}

// RecordOperatorResume checks a decision against the operation's current hold
// and stores it. It neither changes the operation nor calls an adapter.
func RecordOperatorResume(decisions OperatorResumeStore, decision OperatorResume, now time.Time) (store.OperatorResumeRecord, error) {
	current, err := decisions.GetOperation(decision.OperationID)
	if err != nil {
		return store.OperatorResumeRecord{}, err
	}
	operation := current.Record
	step, err := resumableStep(operation, now)
	if err != nil {
		return store.OperatorResumeRecord{}, err
	}
	if step.StepID != decision.StepID {
		return store.OperatorResumeRecord{}, fmt.Errorf("the operation is held at step %q, not %q", step.StepID, decision.StepID)
	}
	if err := checkResumeExecution(step, decision.ExecutionID); err != nil {
		return store.OperatorResumeRecord{}, err
	}
	return decisions.RecordOperatorResume(store.OperatorResumeRecord{
		OperationID: operation.OperationID, OperationType: operation.OperationType,
		ServerID: operation.Target.ServerID, EnvironmentID: operation.Target.EnvironmentID,
		StepID: step.StepID, StepAttempt: step.Attempt, HoldCode: holdCode(operation), HeldAt: operation.UpdatedAt,
		Operator: decision.Operator, Evidence: decision.Evidence, ExecutionID: decision.ExecutionID, RecordedAt: now.UTC(),
	})
}

// HeldStep returns the step a suspended operation stopped at: the one with an
// unresolved outcome or, when every dispatched step finished, the next one.
func HeldStep(operation store.OperationRecord) (store.OperationStep, bool) {
	index := activeStepIndex(operation)
	if index < 0 {
		index = firstPendingStep(operation)
	}
	if index < 0 {
		return store.OperationStep{}, false
	}
	return operation.Steps[index], true
}

// resumableStep returns the held step of a provision that may be resumed.
func resumableStep(operation store.OperationRecord, now time.Time) (store.OperationStep, error) {
	if operation.OperationType != "server.provision" || operation.Status != protocolstate.OperationNeedsOperator {
		return store.OperationStep{}, ErrResumeNotHeld
	}
	if operation.Deadline != nil && !now.Before(*operation.Deadline) {
		return store.OperationStep{}, ErrResumeDeadline
	}
	step, ok := HeldStep(operation)
	if !ok {
		return store.OperationStep{}, ErrResumeNoStep
	}
	return step, nil
}

// checkResumeExecution requires an execution ID exactly where an inspection
// can confirm it, and refuses a dispatched call that nothing can confirm.
func checkResumeExecution(step store.OperationStep, executionID string) error {
	if step.Status != protocolstate.StepPending {
		switch step.StepID {
		case provisionInstallStep, provisionCreateUnitStep:
			return fmt.Errorf("%s: %w", step.CapabilityName, ErrResumeNoProof)
		case provisionBootstrapStep, provisionRestoreStep:
			return checkNamedExecution(step, executionID)
		}
	}
	if executionID != "" {
		return ErrResumeUnusedID
	}
	return nil
}

func checkNamedExecution(step store.OperationStep, executionID string) error {
	if executionID == "" {
		return fmt.Errorf("%s: %w", step.CapabilityName, ErrResumeNeedsID)
	}
	if len(step.ExternalOperationRef) == 0 {
		return nil
	}
	recorded, ok := decodeProvisionRef(step.ExternalOperationRef)
	if !ok || recorded.ExternalID != executionID {
		return ErrResumeConflictingID
	}
	return nil
}

// holdCode is the error code the operation was suspended with.
func holdCode(operation store.OperationRecord) string {
	var held struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(operation.Error, &held) != nil || held.Code == "" {
		return "unknown"
	}
	return held.Code
}

// RecordedResumeAuthorizer authorizes Engine.Resume only for a decision that
// an operator recorded for the operation's exact current hold.
type RecordedResumeAuthorizer struct {
	decisions OperatorResumeSource
	now       func() time.Time
}

var _ ResumeAuthorizer = (*RecordedResumeAuthorizer)(nil)

// NewRecordedResumeAuthorizer uses the system clock. Without a source of
// decisions the authorizer refuses every resume.
func NewRecordedResumeAuthorizer(decisions OperatorResumeSource) *RecordedResumeAuthorizer {
	return &RecordedResumeAuthorizer{decisions: decisions, now: time.Now}
}

// AuthorizeResume repeats the checks made when the decision was recorded,
// because the deadline may have passed since.
func (a *RecordedResumeAuthorizer) AuthorizeResume(ctx context.Context, operatorID string, operation store.OperationRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.decisions == nil {
		return errors.New("operator resume source is required")
	}
	step, err := resumableStep(operation, a.now())
	if err != nil {
		return err
	}
	decision, err := a.decisions.LatestOperatorResume(operation.OperationID)
	if errors.Is(err, store.ErrOperatorResumeNotFound) {
		return ErrResumeNotRecorded
	}
	if err != nil {
		return err
	}
	if !DecidesHold(decision, operation) || !decidesStep(decision, step) {
		return ErrResumeNotRecorded
	}
	if decision.Operator != operatorID {
		return ErrResumeOperator
	}
	return checkResumeExecution(step, decision.ExecutionID)
}

// DecidesHold reports whether the decision is for the operation's current
// hold. A decision that was already applied, or that belongs to an earlier
// hold, is not.
func DecidesHold(decision store.OperatorResumeRecord, operation store.OperationRecord) bool {
	return operation.Status == protocolstate.OperationNeedsOperator &&
		decision.OperationID == operation.OperationID && decision.HeldAt.Equal(operation.UpdatedAt)
}

func decidesStep(decision store.OperatorResumeRecord, step store.OperationStep) bool {
	return decision.StepID == step.StepID && decision.StepAttempt == step.Attempt
}
