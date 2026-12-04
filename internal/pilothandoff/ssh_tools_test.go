package pilothandoff

import (
	"fmt"
	"os"
	"testing"
)

// requireSSHToolsEnv, set to "1", turns a missing or failing ssh or sshd into
// a test failure. CI sets it so the host-key handoff tests (requirement L87)
// always run there; local runs without OpenSSH still skip.
const requireSSHToolsEnv = "GSC_REQUIRE_SSH_TOOLS"

// sshToolReporter is the part of testing.TB that missingSSHTool uses.
type sshToolReporter interface {
	Helper()
	Fatalf(format string, args ...any)
	Skipf(format string, args ...any)
}

// missingSSHTool skips the test, or fails it when requireSSHToolsEnv is "1".
func missingSSHTool(t sshToolReporter, format string, args ...any) {
	t.Helper()
	reason := fmt.Sprintf(format, args...)
	if os.Getenv(requireSSHToolsEnv) == "1" {
		t.Fatalf("%s; %s=1 requires the host-key handoff tests to run", reason, requireSSHToolsEnv)
		return
	}
	t.Skipf("%s", reason)
}

type recordedSSHToolReport struct{ fatal, skip string }

func (r *recordedSSHToolReport) Helper() {}
func (r *recordedSSHToolReport) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
}
func (r *recordedSSHToolReport) Skipf(format string, args ...any) {
	r.skip = fmt.Sprintf(format, args...)
}

func TestMissingSSHToolSkipsUnlessRequired(t *testing.T) {
	tests := []struct {
		name, env, fatal, skip string
	}{
		{"not required", "", "", "sshd is not installed"},
		{"other value", "true", "", "sshd is not installed"},
		{"required", "1", "sshd is not installed; GSC_REQUIRE_SSH_TOOLS=1 requires the host-key handoff tests to run", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(requireSSHToolsEnv, test.env)
			var got recordedSSHToolReport
			missingSSHTool(&got, "%s is not installed", "sshd")
			if got.fatal != test.fatal || got.skip != test.skip {
				t.Fatalf("missingSSHTool reported fatal=%q skip=%q, want fatal=%q skip=%q", got.fatal, got.skip, test.fatal, test.skip)
			}
		})
	}
}
