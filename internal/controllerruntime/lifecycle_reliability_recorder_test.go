package controllerruntime_test

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// reliabilityRecorder writes the report whenever a trial starts or ends, so
// a killed run keeps every finished trial and names the ones it cut off.
type reliabilityRecorder struct {
	path    string
	started time.Time

	mu     sync.Mutex
	report *reliabilityReport
}

// begin records that trial index runs, before it can fail.
func (r *reliabilityRecorder) begin(index int) error {
	return r.update(func() { r.report.Unfinished = append(r.report.Unfinished, index) })
}

// failing records that trial index has failed although it still runs, so the
// failure is kept if the trial then hangs or is cut off.
func (r *reliabilityRecorder) failing(index int) error {
	return r.update(func() {
		if !slices.Contains(r.report.Failing, index) {
			r.report.Failing = append(r.report.Failing, index)
		}
	})
}

// end records the trial's result. Its record must be classified already.
func (r *reliabilityRecorder) end(record trialRecord) error {
	ended := func(index int) bool { return index == record.Index }
	return r.update(func() {
		r.report.Unfinished = slices.DeleteFunc(r.report.Unfinished, ended)
		r.report.Failing = slices.DeleteFunc(r.report.Failing, ended)
		r.report.add(record)
	})
}

func (r *reliabilityRecorder) update(change func()) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
	r.report.finish(time.Since(r.started))
	if err := r.report.write(r.path); err != nil {
		return fmt.Errorf("write the reliability report: %w", err)
	}
	return nil
}
