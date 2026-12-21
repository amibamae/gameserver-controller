package controllerruntime

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// referenceRefuseCalls, when present, names a capability the scripted
// adapters refuse before it takes effect, as during an outage of the
// provider, host or game server behind it. A refused call never reaches the
// adapter's call log; it is recorded in referenceRefusedCalls instead.
const (
	referenceRefuseCalls  = "refuse-calls.json"
	referenceRefusedCalls = "refused.jsonl"
)

var errReferenceOutage = errors.New("the dependency is unavailable")

// ManagementReferenceRefusal is one call the scripted adapters refused during
// an outage. CallsBefore is how many calls had reached the refusing adapter
// before it, which places the refusal among that adapter's calls.
type ManagementReferenceRefusal struct {
	Capability  string `json:"capability"`
	CallsBefore int    `json:"calls_before"`
}

// admit refuses a call during an outage of its capability and logs any
// other call as one that reached the adapter.
func (p *referenceProvider) admit(call referenceCall) error {
	if err := p.refuseCallIfRequested(call.Capability, p.callLog()); err != nil {
		return err
	}
	return p.log(call)
}

// refuseCallIfRequested records and refuses a call of the refused
// capability, placed after the calls already in callLog. An outage the test
// ended while the call arrived refuses nothing.
func (p *referenceProvider) refuseCallIfRequested(capability, callLog string) error {
	var refused string
	err := referenceReadJSON(filepath.Join(p.directory, referenceRefuseCalls), &refused)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if refused != capability {
		return nil
	}
	calls, countErr := referenceJSONLines(callLog)
	refusal := ManagementReferenceRefusal{Capability: capability, CallsBefore: len(calls)}
	appendErr := appendReferenceJSONLine(filepath.Join(p.directory, referenceRefusedCalls), refusal)
	return errors.Join(countErr, appendErr, errReferenceOutage)
}

// RefuseCalls makes the scripted adapters refuse every call of capability
// before it takes effect, until EndRefusals.
func (f ManagementReferenceFixture) RefuseCalls(t *testing.T, capability string) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceRefuseCalls), capability); err != nil {
		t.Fatal(err)
	}
}

// EndRefusals ends the outage RefuseCalls began.
func (f ManagementReferenceFixture) EndRefusals(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.f.dir, referenceRefuseCalls)); err != nil {
		t.Fatal(err)
	}
}

// Refusals returns the calls the scripted adapters refused, in order.
func (f ManagementReferenceFixture) Refusals(t *testing.T) []ManagementReferenceRefusal {
	t.Helper()
	refusals, err := readReferenceRefusals(f.f.dir)
	if err != nil {
		t.Fatal(err)
	}
	return refusals
}

// readReferenceRefusals reads the refusals recorded in directory.
func readReferenceRefusals(directory string) ([]ManagementReferenceRefusal, error) {
	lines, err := referenceJSONLines(filepath.Join(directory, referenceRefusedCalls))
	if err != nil {
		return nil, err
	}
	refusals := make([]ManagementReferenceRefusal, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &refusals[i]); err != nil {
			return nil, err
		}
	}
	return refusals, nil
}

// referenceJSONLines returns the lines of a JSON-lines record. A missing or
// empty record has none.
func referenceJSONLines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}
