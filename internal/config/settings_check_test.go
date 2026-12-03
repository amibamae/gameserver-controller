package config

import (
	"reflect"
	"strings"
	"testing"
)

// newSettingsCheck returns a SettingsCheck for the example implementation
// that records problems into the returned slice.
func newSettingsCheck() (SettingsCheck, *[]string) {
	problems := []string{}
	check := SettingsCheck{
		label:    "adapters[0]",
		problems: &problems,
		Profile:  AdapterProfile{ID: "game.paper", Implementation: "example"},
	}
	return check, &problems
}

func TestSettingsCheckFailRecordsPrefixedProblemOnlyWhenNotOK(t *testing.T) {
	tests := []struct {
		name string
		ok   bool
		want []string
	}{
		{name: "ok", ok: true, want: []string{}},
		{name: "not ok", ok: false, want: []string{"adapters[0].example.mode must be ok"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			check, problems := newSettingsCheck()
			check.Fail(test.ok, "mode must be ok")
			if !reflect.DeepEqual(*problems, test.want) {
				t.Fatalf("problems = %q, want %q", *problems, test.want)
			}
		})
	}
}

func TestSettingsCheckFailMatchesRequire(t *testing.T) {
	failCheck, failProblems := newSettingsCheck()
	requireCheck, requireProblems := newSettingsCheck()
	for _, ok := range []bool{false, true, false} {
		failCheck.Fail(ok, "region must be set")
		requireCheck.Require(ok, "region must be set")
	}
	want := []string{"adapters[0].example.region must be set", "adapters[0].example.region must be set"}
	if !reflect.DeepEqual(*failProblems, want) {
		t.Fatalf("Fail problems = %q, want %q", *failProblems, want)
	}
	if !reflect.DeepEqual(*requireProblems, *failProblems) {
		t.Fatalf("Require problems = %q, Fail problems = %q", *requireProblems, *failProblems)
	}
}

// failSettings is a test-only implementation whose Validate reports its
// problem through Fail, so the full Parse pipeline exercises it.
type failSettings struct {
	Region string `yaml:"region"`
}

func (s *failSettings) Validate(check SettingsCheck) {
	check.Fail(s.Region != "", "region must be set")
}

func init() {
	RegisterImplementation(Implementation{Name: "fail_example", Category: "game", Secrets: []string{},
		NewSettings: func() ImplementationSettings { return &failSettings{} }})
}

func TestSettingsCheckFailReachesParseErrors(t *testing.T) {
	tests := map[string]struct {
		region  string
		wantErr string
	}{
		"region set":     {region: "eu"},
		"region missing": {region: `""`, wantErr: "configuration is invalid:\n - adapters[4].fail_example.region must be set"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			profile := "  - id: game.paper\n    category: game\n    implementation: fail_example\n    fail_example:\n      region: " + test.region + "\n"
			_, err := Parse(strings.NewReader(withExample(profile)))
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("Parse error = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != test.wantErr {
				t.Fatalf("Parse error = %v, want %q", err, test.wantErr)
			}
		})
	}
}
