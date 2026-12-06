package integrationmonitor

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Conformance requirement (integration.notification.send): a delivery result
// counts only when it names the sent event; anything else is outcome_unknown.
// These tests drive Dispatcher.deliver with the published vector's outputs.

// sendVectorCase is one evaluation of the published send vector.
type sendVectorCase struct {
	Event  Event
	Output map[string]any
}

// loadSendVectorCase returns the input event and delivery output of one case.
func loadSendVectorCase(t *testing.T, caseID string) sendVectorCase {
	t.Helper()
	var vector struct {
		Input struct {
			Evaluations []struct {
				CaseID string `json:"case_id"`
				Input  struct {
					Event Event `json:"event"`
				} `json:"input"`
				Output map[string]any `json:"output"`
			} `json:"evaluations"`
		} `json:"input"`
	}
	readVector(t, "notification-send-outcome-and-privacy.json", &vector)
	for _, evaluation := range vector.Input.Evaluations {
		if evaluation.CaseID == caseID {
			return sendVectorCase{Event: evaluation.Input.Event, Output: evaluation.Output}
		}
	}
	t.Fatalf("send vector has no case %q", caseID)
	return sendVectorCase{}
}

// answerInvoker answers every send with the same raw output.
type answerInvoker struct {
	output []byte
	calls  int
}

func (a *answerInvoker) ProtocolVersion() string { return "0.21.0-draft" }

func (a *answerInvoker) Invoke(_ context.Context, _ string, request adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	a.calls++
	result := adapter.InvokeResult{Outcome: adapter.OutcomeCompleted, Output: a.output, ObservedAt: time.Now()}
	return adapter.InvokeResponse{JSONRPC: "2.0", ID: request.ID, Result: result}, nil
}

// deliveryRecord is what one deliver call did: sends, waits and the final log.
type deliveryRecord struct {
	sends   int
	waits   []time.Duration
	message string
	fields  map[string]any
}

func deliverWithAnswer(t *testing.T, event Event, output map[string]any) deliveryRecord {
	t.Helper()
	raw, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	invoker := &answerInvoker{output: raw}
	var record deliveryRecord
	dispatcher := NewDispatcher(invoker, nil, func(message string, fields map[string]any) {
		record.message, record.fields = message, fields
	})
	dispatcher.sleep = func(_ context.Context, delay time.Duration) bool {
		record.waits = append(record.waits, delay)
		return true
	}
	dispatcher.deliver(context.Background(), Destination{AdapterID: "notify.test", EnvironmentID: event.EnvironmentID}, event)
	record.sends = invoker.calls
	return record
}

func TestSendResultMustNameTheSentEvent(t *testing.T) {
	retryWaits := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}
	withoutEventID := func(output map[string]any) map[string]any {
		trimmed := map[string]any{}
		for key, value := range output {
			if key != "event_id" {
				trimmed[key] = value
			}
		}
		return trimmed
	}
	withEmptyEventID := func(output map[string]any) map[string]any {
		cleared := withoutEventID(output)
		cleared["event_id"] = ""
		return cleared
	}
	identity := func(output map[string]any) map[string]any { return output }
	tests := []struct {
		name      string
		vectorID  string
		shape     func(map[string]any) map[string]any
		sends     int
		waits     []time.Duration
		message   string
		outcome   string
		wantFinal bool
	}{
		{"another event id is outcome_unknown and retried", "output-for-another-event-counts-as-unknown", identity,
			MaxAttempts, retryWaits, "notification not delivered", Unknown, false},
		{"missing event id is outcome_unknown and retried", "delivered-on-first-attempt", withoutEventID,
			MaxAttempts, retryWaits, "notification not delivered", Unknown, false},
		{"empty event id is outcome_unknown and retried", "delivered-on-first-attempt", withEmptyEventID,
			MaxAttempts, retryWaits, "notification not delivered", Unknown, false},
		{"matching delivered is final", "delivered-on-first-attempt", identity,
			1, nil, "notification delivered", Delivered, true},
		{"matching rejected is final", "rejected-is-final", identity,
			1, nil, "notification not delivered", Rejected, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vector := loadSendVectorCase(t, tt.vectorID)
			record := deliverWithAnswer(t, vector.Event, tt.shape(vector.Output))
			if record.sends != tt.sends {
				t.Errorf("sends = %d, want %d", record.sends, tt.sends)
			}
			if !slices.Equal(record.waits, tt.waits) {
				t.Errorf("waits = %v, want %v", record.waits, tt.waits)
			}
			if record.message != tt.message {
				t.Errorf("log message = %q, want %q", record.message, tt.message)
			}
			if record.fields["outcome"] != tt.outcome || record.fields["attempt"] != tt.sends || record.fields["event_id"] != vector.Event.EventID {
				t.Errorf("log fields = %v, want outcome %q after attempt %d for %s", record.fields, tt.outcome, tt.sends, vector.Event.EventID)
			}
			if tt.wantFinal && len(record.waits) != 0 {
				t.Errorf("a final outcome was retried: %v", record.waits)
			}
		})
	}
}
