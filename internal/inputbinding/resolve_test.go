package inputbinding

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestResolveCopiesEarlierSucceededOutputIntoAbsentField(t *testing.T) {
	steps := []Step{
		{StepID: "create", Status: "succeeded", Output: json.RawMessage(`{"instance":{"id":"vm-1"}}`)},
		{StepID: "configure", Status: "pending", Input: json.RawMessage(`{"region":"sea"}`), Binding: []Binding{{TargetPointer: "/instance_id", SourceStepID: "create", SourcePointer: "/instance/id"}}},
	}
	got, err := Resolve(steps, 1)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"instance_id":"vm-1","region":"sea"}` {
		t.Fatalf("unexpected resolved input: %s", got)
	}
}

func TestResolveRejectsNonEarlierOrIncompleteSources(t *testing.T) {
	for name, status := range map[string]string{"pending": "pending", "running": "running", "unknown": "outcome_unknown"} {
		t.Run(name, func(t *testing.T) {
			steps := []Step{
				{StepID: "create", Status: status, Output: json.RawMessage(`{"id":"vm-1"}`)},
				{StepID: "configure", Status: "pending", Input: json.RawMessage(`{}`), Binding: []Binding{{TargetPointer: "/id", SourceStepID: "create", SourcePointer: "/id"}}},
			}
			if _, err := Resolve(steps, 1); err == nil {
				t.Fatal("Resolve accepted a source that had not succeeded")
			}
		})
	}
}

func TestResolveRejectsOverwritesOverlapsAndBadPointers(t *testing.T) {
	base := []Step{
		{StepID: "create", Status: "succeeded", Output: json.RawMessage(`{"id":"vm-1","region":"sea"}`)},
		{StepID: "configure", Status: "pending", Input: json.RawMessage(`{"id":"planned"}`), Binding: []Binding{{TargetPointer: "/id", SourceStepID: "create", SourcePointer: "/id"}}},
	}
	if _, err := Resolve(base, 1); err == nil {
		t.Fatal("Resolve overwrote a planned input value")
	}

	base[1].Input = json.RawMessage(`{}`)
	base[1].Binding = []Binding{
		{TargetPointer: "/instance", SourceStepID: "create", SourcePointer: "/id"},
		{TargetPointer: "/instance/id", SourceStepID: "create", SourcePointer: "/id"},
	}
	if _, err := Resolve(base, 1); err == nil {
		t.Fatal("Resolve accepted overlapping destinations")
	}

	base[1].Binding = []Binding{{TargetPointer: "/bad~2escape", SourceStepID: "create", SourcePointer: "/id"}}
	if _, err := Resolve(base, 1); err == nil {
		t.Fatal("Resolve accepted an invalid JSON Pointer escape")
	}
}

func TestResolveRejectsOutOfRangeArrayPointerWithoutOverflow(t *testing.T) {
	steps := []Step{
		{StepID: "create", Status: "succeeded", Output: json.RawMessage(`{"items":["vm-1"]}`)},
		{StepID: "configure", Status: "pending", Input: json.RawMessage(`{}`), Binding: []Binding{{TargetPointer: "/id", SourceStepID: "create", SourcePointer: "/items/999999999999999999999999999999"}}},
	}
	if _, err := Resolve(steps, 1); err == nil {
		t.Fatal("Resolve accepted an out-of-range array index")
	}
}

func TestResolveFillsAbsentMembersWithinPlannedArrayObjects(t *testing.T) {
	steps := []Step{
		{StepID: "upload", Status: "succeeded", Output: json.RawMessage(`{"object_ref":{"version_id":"v1"}}`)},
		{
			StepID: "validate", Status: "pending",
			Input: json.RawMessage(`{"manifest":{"objects":[{"data_set_id":"world"},{"data_set_id":"plugins"}]}}`),
			Binding: []Binding{{
				TargetPointer: "/manifest/objects/1/object_ref", SourceStepID: "upload", SourcePointer: "/object_ref",
			}},
		},
	}
	got, err := Resolve(steps, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"manifest":{"objects":[{"data_set_id":"world"},{"data_set_id":"plugins","object_ref":{"version_id":"v1"}}]}}`
	if string(got) != want {
		t.Fatalf("resolved input = %s, want %s", got, want)
	}
}

func TestResolveRejectsUnsafeArrayMemberTargets(t *testing.T) {
	tests := []struct {
		name   string
		target string
		refuse string
	}{
		{"replace array element", "/objects/0", "target parent is not an object"},
		{"replace planned field", "/objects/0/key", "target field already has a planned value"},
		{"scalar element", "/objects/1/object_ref", "target parent is not an object"},
		{"null element", "/objects/2/object_ref", "target parent is not an object"},
		{"out of range", "/objects/3/object_ref", "target array index is invalid"},
		{"append position", "/objects/-/object_ref", "target array index is invalid"},
		{"leading zero", "/objects/00/object_ref", "target array index is invalid"},
		{"leading sign", "/objects/+0/object_ref", "target array index is invalid"},
		{"negative", "/objects/-1/object_ref", "target array index is invalid"},
		{"exceeds int", "/objects/9223372036854775808/object_ref", "target array index is invalid"},
		{"overflow", "/objects/18446744073709551616/object_ref", "target array index is invalid"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			steps := []Step{
				{StepID: "upload", Status: "succeeded", Output: json.RawMessage(`{"key":"uploaded"}`)},
				{
					StepID: "validate", Status: "pending", Input: json.RawMessage(`{"objects":[{"key":"planned"},"scalar",null]}`),
					Binding: []Binding{{TargetPointer: test.target, SourceStepID: "upload", SourcePointer: "/key"}},
				},
			}
			want := fmt.Sprintf("binding target %q: %s", test.target, test.refuse)
			got, err := Resolve(steps, 1)
			if got != nil || err == nil || err.Error() != want {
				t.Fatalf("resolved input = %s, error = %v, want %q", got, err, want)
			}
		})
	}
}
