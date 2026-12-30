package workflow

import "github.com/amibamae/gameserver-controller/internal/store"

// RetryInterruptedRead keeps an inspection that a controller stop cut short,
// so the next run repeats it. Failing the operation there would mark a healthy
// running server degraded, although nothing was saved or stopped.
func (w *ServerStopWorkflow) RetryInterruptedRead(operation store.OperationRecord, step store.OperationStep) bool {
	return operation.OperationType == "server.stop" && stopStepOnlyInspects(step.StepID)
}

// FailInterruptedLastRead is true because a held stop cannot be resumed and
// keeps its server locked, while a failed one releases it.
func (w *ServerStopWorkflow) FailInterruptedLastRead() bool { return true }

// stopStepOnlyInspects reports whether stepID only observes the instance or
// the unit, so repeating it changes nothing.
func stopStepOnlyInspects(stepID string) bool {
	return stepID == stopInspectInstanceStep || stepID == stopInspectUnitStep
}
