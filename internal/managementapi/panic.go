package managementapi

import (
	"net/http"
	"strings"

	"github.com/amibamae/gameserver-controller/internal/panicguard"
)

// problemInternal answers a request whose handler panicked. The panic can
// come after an operation was durably accepted, so the message does not claim
// that nothing happened.
var problemInternal = protocolError{Code: "core.workflow.internal_error", Category: "internal", Message: "The controller failed unexpectedly while handling this request. The request may have taken effect."}

// ContainPanics answers a panic in next with a protocol error and logs its
// type and stack, never its value, which can quote a credential. Without it,
// net/http would log the value and drop the connection. If the response has
// already started, the connection is aborted, so the client cannot mistake a
// cut-off answer for a complete one. http.ErrAbortHandler passes through.
func ContainPanics(next http.Handler, log func(string, map[string]any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := &startedResponse{ResponseWriter: w}
		defer func() {
			cause := recover()
			if cause == nil {
				return
			}
			if cause == http.ErrAbortHandler {
				panic(http.ErrAbortHandler)
			}
			contained := panicguard.New("management request", cause)
			log("management request panicked", map[string]any{"method": loggedMethod(r.Method), "path": loggedPath(r.URL.Path),
				"panic_type": contained.Kind, "stack": contained.Stack})
			if response.started {
				panic(http.ErrAbortHandler)
			}
			// Headers set for the abandoned answer do not describe this one.
			clear(w.Header())
			writeProtocolProblem(w, http.StatusInternalServerError, "Internal Server Error", problemInternal)
		}()
		next.ServeHTTP(response, r)
	})
}

// startedResponse records whether the handler began its response. It has no
// Unwrap method on purpose: flushing or hijacking through
// http.ResponseController would start a response unseen, so those calls
// report http.ErrNotSupported. No management route uses them.
type startedResponse struct {
	http.ResponseWriter
	started bool
}

func (s *startedResponse) WriteHeader(status int) {
	s.started = true
	s.ResponseWriter.WriteHeader(status)
}

func (s *startedResponse) Write(body []byte) (int, error) {
	s.started = true
	return s.ResponseWriter.Write(body)
}

// loggedMethod returns a standard method name, or "other": a client can send
// any token as the method.
func loggedMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return "other"
	}
}

// routeWords are the fixed path segments of the management routes.
var routeWords = map[string]bool{"": true, "v1": true, "servers": true, "operations": true,
	"capabilities": true, "cancel": true, "events": true}

// maxLoggedSegments covers the longest route, /v1/servers/{server_id}/operations.
const maxLoggedSegments = 5

// loggedPath keeps the fixed route words of a path and replaces everything
// else, because a client can put a secret in a path. The part after the
// longest route is replaced as a whole, which bounds the length.
func loggedPath(path string) string {
	segments := strings.SplitN(path, "/", maxLoggedSegments+1)
	for i, segment := range segments {
		if !routeWords[segment] {
			segments[i] = "{value}"
		}
	}
	return strings.Join(segments, "/")
}
