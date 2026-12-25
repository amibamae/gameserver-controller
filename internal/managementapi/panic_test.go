package managementapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

// panicSecret stands for a credential that a panic value quotes.
const panicSecret = "Bearer gsc_do-not-log-this"

type loggedEvent struct {
	message string
	fields  map[string]any
}

// servePanicking runs handler inside ContainPanics. It returns the response,
// the logged events and the panic that left ContainPanics, if any.
func servePanicking(request *http.Request, handler http.HandlerFunc) (response *httptest.ResponseRecorder, events []loggedEvent, escaped any) {
	response = httptest.NewRecorder()
	defer func() { escaped = recover() }()
	ContainPanics(handler, func(message string, fields map[string]any) {
		events = append(events, loggedEvent{message, fields})
	}).ServeHTTP(response, request)
	return response, events, nil
}

func requirePanicEvent(t *testing.T, events []loggedEvent, method, path, kind string) {
	t.Helper()
	if len(events) != 1 || events[0].message != "management request panicked" || len(events[0].fields) != 4 {
		t.Fatalf("events = %+v, want one management request panic", events)
	}
	fields := events[0].fields
	if fields["method"] != method || fields["path"] != path || fields["panic_type"] != kind {
		t.Fatalf("event = %v %v %v, want %s %s %s", fields["method"], fields["path"], fields["panic_type"], method, path, kind)
	}
	stack, _ := fields["stack"].(string)
	if !strings.Contains(stack, "panicInHandler") {
		t.Fatalf("stack does not name the panicking function:\n%s", stack)
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "do-not-log-this") {
		t.Fatalf("the log event has the panic value: %s", encoded)
	}
}

func panicInHandler(value any) { panic(value) }

func TestContainPanicsAnswersWithOneProtocolError(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/v1/servers/"+"do-not-log-this"+"/operations?token=do-not-log-this", nil)
	response, events, escaped := servePanicking(request, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/v1/operations/op-1")
		w.Header().Set("Content-Length", "5")
		panicInHandler(errors.New(panicSecret))
	})
	if escaped != nil {
		t.Fatalf("panic %v left ContainPanics", escaped)
	}
	requirePanicEvent(t, events, "POST", "/v1/servers/{value}/operations", "*errors.errorString")
	if response.Code != http.StatusInternalServerError || len(response.Header()) != 2 ||
		response.Header().Get("Content-Type") != "application/problem+json" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, headers %v", response.Code, response.Header())
	}
	want := `{"type":"about:blank","title":"Internal Server Error","status":500,"protocol_error":{"code":"core.workflow.internal_error","category":"internal",` +
		`"message":"The controller failed unexpectedly while handling this request. The request may have taken effect.","retryable":false}}` + "\n"
	if response.Body.String() != want {
		t.Fatalf("body = %s, want %s", response.Body, want)
	}
	requireSchemaValidProtocolError(t, response.Body.Bytes())
}

func requireSchemaValidProtocolError(t *testing.T, problem []byte) {
	t.Helper()
	var body struct {
		ProtocolError json.RawMessage `json:"protocol_error"`
	}
	if err := json.Unmarshal(problem, &body); err != nil {
		t.Fatal(err)
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := schemas.ValidateJSON("urn:gameserver-controller:1.0.0:common:protocol-error", body.ProtocolError); err != nil {
		t.Fatalf("protocol_error is not schema-valid: %v", err)
	}
}

func TestContainPanicsAbortsAStartedResponse(t *testing.T) {
	for name, start := range map[string]func(http.ResponseWriter){
		"status written": func(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) },
		"body written": func(w http.ResponseWriter) {
			if _, err := w.Write([]byte("partial")); err != nil {
				t.Errorf("write: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			response, events, escaped := servePanicking(httptest.NewRequest(http.MethodGet, "/v1/servers", nil), func(w http.ResponseWriter, _ *http.Request) {
				start(w)
				panicInHandler(panicSecret)
			})
			if escaped != http.ErrAbortHandler {
				t.Fatalf("panic %v left ContainPanics, want http.ErrAbortHandler", escaped)
			}
			requirePanicEvent(t, events, "GET", "/v1/servers", "string")
			if body := response.Body.String(); body != "" && body != "partial" {
				t.Fatalf("a second body was written: %q", body)
			}
		})
	}
}

func TestContainPanicsPassesAnAbortThrough(t *testing.T) {
	response, events, escaped := servePanicking(httptest.NewRequest(http.MethodGet, "/v1/servers", nil), func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	})
	if escaped != http.ErrAbortHandler || len(events) != 0 || response.Body.Len() != 0 {
		t.Fatalf("escaped %v, events %v, body %q; want a silent abort", escaped, events, response.Body)
	}
}

func TestContainPanicsLeavesAnOrdinaryResponseAlone(t *testing.T) {
	response, events, escaped := servePanicking(httptest.NewRequest(http.MethodGet, "/v1/servers", nil), func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("flush = %v, want http.ErrNotSupported", err)
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"operation_id": "op-1"})
	})
	if escaped != nil || len(events) != 0 || response.Code != http.StatusAccepted || response.Body.String() != "{\"operation_id\":\"op-1\"}\n" {
		t.Fatalf("escaped %v, events %v, status %d, body %q", escaped, events, response.Code, response.Body)
	}
}

func TestLoggedMethod(t *testing.T) {
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "CONNECT", "OPTIONS", "TRACE"} {
		if got := loggedMethod(method); got != method {
			t.Errorf("loggedMethod(%q) = %q", method, got)
		}
	}
	for _, method := range []string{"", "get", "do-not-log-this"} {
		if got := loggedMethod(method); got != "other" {
			t.Errorf("loggedMethod(%q) = %q, want other", method, got)
		}
	}
}

func TestLoggedPathKeepsOnlyRouteWords(t *testing.T) {
	for path, want := range map[string]string{
		"":                                      "",
		"/":                                     "/",
		"/v1/capabilities":                      "/v1/capabilities",
		"/v1/servers":                           "/v1/servers",
		"/v1/servers/server-1":                  "/v1/servers/{value}",
		"/v1/servers/server-1/operations":       "/v1/servers/{value}/operations",
		"/v1/operations/op-1":                   "/v1/operations/{value}",
		"/v1/operations/op-1/cancel":            "/v1/operations/{value}/cancel",
		"/v1/operations/op-1/events":            "/v1/operations/{value}/events",
		"/v1/operations/op-1/events/":           "/v1/operations/{value}/events/",
		"/v1/operations/op-1/events/a/b":        "/v1/operations/{value}/events/{value}",
		"do-not-log-this":                       "{value}",
		"/v1" + strings.Repeat("/servers", 1e5): "/v1/servers/servers/servers/{value}",
	} {
		if got := loggedPath(path); got != want {
			t.Errorf("loggedPath(%.60q) = %.200q, want %q", path, got, want)
		}
	}
}
