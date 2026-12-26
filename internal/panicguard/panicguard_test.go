package panicguard

import (
	"errors"
	"strings"
	"testing"
)

func recovered(run func()) (contained *Error) {
	defer func() { contained = New("test work", recover()) }()
	run()
	return nil
}

func failingFrame(value any) { panic(value) }

func TestNewKeepsTheTypeAndStackButNotTheValue(t *testing.T) {
	const canary = "secret-canary"
	cases := []struct {
		name  string
		value any
		want  string
	}{
		{"string", canary, "test work panicked (string)"},
		{"error", errors.New(canary), "test work panicked (*errors.errorString)"},
		{"struct", struct{ Token string }{canary}, "test work panicked (struct { Token string })"},
		{"nil", nil, "test work panicked (*runtime.PanicNilError)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			contained := recovered(func() { failingFrame(tc.value) })
			if got := contained.Error(); got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
			if !strings.Contains(contained.Stack, "failingFrame") {
				t.Fatalf("stack does not name the failing frame:\n%s", contained.Stack)
			}
			if strings.Contains(contained.Error()+contained.Stack, canary) {
				t.Fatal("the panic value was kept")
			}
		})
	}
}
