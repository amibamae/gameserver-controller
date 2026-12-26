package adapter_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// panicCanary stands for a credential that an adapter's panic value carries.
const panicCanary = "panic-canary-token"

func panickingResponse(adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	panic("provider client failed with " + panicCanary)
}

// TestInvokeContainsAnAdapterPanic pins that a panicking adapter fails its own
// call instead of stopping the controller process.
func TestInvokeContainsAnAdapterPanic(t *testing.T) {
	h := newInspectHarness(t)
	healthy := h.adapter.respond
	h.adapter.respond = panickingResponse
	response, err := h.invoke(context.Background())
	var failure *adapter.InvocationError
	if !errors.As(err, &failure) {
		t.Fatalf("invoke error = %v, want an invocation error", err)
	}
	if failure.MayHaveSideEffects {
		t.Fatal("a panicking read-only call was reported as possibly changing state")
	}
	if got := err.Error(); got != "adapter call panicked (string)" {
		t.Fatalf("invoke error = %q", got)
	}
	if response.ID != "" {
		t.Fatalf("a panicking call returned a response: %+v", response)
	}
	h.adapter.respond = healthy
	if _, err := h.invoke(context.Background()); err != nil {
		t.Fatalf("the adapter was unusable after a contained panic: %v", err)
	}
}

func TestInvokeReportsAContainedPanicWithoutItsValue(t *testing.T) {
	h := newInspectHarness(t)
	h.adapter.respond = panickingResponse
	var reports []adapter.CallPanic
	h.registry.ReportPanics(func(report adapter.CallPanic) { reports = append(reports, report) })
	if _, err := h.invoke(context.Background()); err == nil {
		t.Fatal("a panicking call succeeded")
	}
	if len(reports) != 1 {
		t.Fatalf("got %d panic reports, want 1", len(reports))
	}
	report := reports[0]
	if report.AdapterID != h.adapter.descriptor.AdapterID || report.Capability != h.request.Params.Capability {
		t.Fatalf("report names %q/%q", report.AdapterID, report.Capability)
	}
	if report.Panic.Kind != "string" || !strings.Contains(report.Panic.Stack, "panickingResponse") {
		t.Fatalf("report does not locate the panic: %+v", report.Panic)
	}
	if strings.Contains(report.Panic.Stack+report.Panic.Error(), panicCanary) {
		t.Fatal("the panic value reached the report")
	}
}

func TestReportPanicsAcceptsAMissingRegistryOrReceiver(t *testing.T) {
	var missing *adapter.Registry
	missing.ReportPanics(func(adapter.CallPanic) { t.Error("a nil registry reported a panic") })
	h := newInspectHarness(t)
	h.adapter.respond = panickingResponse
	h.registry.ReportPanics(nil)
	if _, err := h.invoke(context.Background()); err == nil || err.Error() != "adapter call panicked (string)" {
		t.Fatalf("invoke error = %v", err)
	}
}
