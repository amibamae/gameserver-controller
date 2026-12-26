package adapter

import (
	"context"

	"github.com/amibamae/gameserver-controller/internal/panicguard"
)

// CallPanic is a panic contained to one adapter call.
type CallPanic struct {
	AdapterID  string
	Capability string
	Panic      *panicguard.Error
}

// ReportPanics sets the receiver for contained adapter panics, replacing any
// earlier one. The receiver runs on the calling goroutine and may be called
// concurrently. A nil registry makes no calls, so it has nothing to report.
func (r *Registry) ReportPanics(report func(CallPanic)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reportPanic = report
}

// callAdapter calls the adapter and turns a panic into an ordinary call
// failure, so one faulty adapter cannot stop the controller. The caller
// treats a mutating call that failed this way as possibly having taken effect.
func (r *Registry) callAdapter(ctx context.Context, registered registeredAdapter, request InvokeRequest) (response InvokeResponse, err error) {
	defer func() {
		if cause := recover(); cause != nil {
			contained := panicguard.New("adapter call", cause)
			r.panicked(CallPanic{AdapterID: registered.descriptor.AdapterID, Capability: request.Params.Capability, Panic: contained})
			response, err = InvokeResponse{}, contained
		}
	}()
	return registered.implementation.Invoke(ctx, request)
}

func (r *Registry) panicked(call CallPanic) {
	r.mu.RLock()
	report := r.reportPanic
	r.mu.RUnlock()
	if report != nil {
		report(call)
	}
}
