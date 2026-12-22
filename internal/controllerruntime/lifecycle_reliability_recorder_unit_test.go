package controllerruntime_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const failingTrialEnv = "GSC_FAILING_TRIAL_REPORT"

// TestHelperFailingTrial is a process whose trial fails in the way its
// environment names. It prints which trials the report lists as failing at
// the moment when the trial could hang.
func TestHelperFailingTrial(t *testing.T) {
	mode, path, found := strings.Cut(os.Getenv(failingTrialEnv), "=")
	if !found {
		return
	}
	config := reliabilityConfig{Trials: 2, scenarios: []string{"a"}}
	run := reliabilityRun{config: config, recorder: &reliabilityRecorder{path: path, started: time.Now(), report: newReliabilityReport(config)}}
	hang := func(w *wakeTrial) { fmt.Println("failing:", readReliabilityReport(w.t, path).Failing) }
	pass := func(*wakeTrial) {}
	switch mode {
	case "scenario fails, checks hang":
		run.trial(t, 1, func(w *wakeTrial) { w.t.Fatal("stopped") }, hang)
	case "violation, scenario hangs":
		run.trial(t, 1, func(w *wakeTrial) { w.violate("x", "broken"); hang(w) }, pass)
	case "checks fail, cleanup hangs":
		run.trial(t, 1, func(w *wakeTrial) { w.t.Cleanup(func() { hang(w) }) }, func(w *wakeTrial) { w.t.Error("broken") })
	case "nothing fails":
		run.trial(t, 1, func(w *wakeTrial) { w.record.Outcome = outcomeSuccess }, hang)
	}
}

// A trial that fails and then hangs never gets a result, so its failure must
// be in the report before anything after it can hang.
func TestTrialReportsItsFailureBeforeItCanHang(t *testing.T) {
	for mode, want := range map[string]string{
		"scenario fails, checks hang": "failing: [1]\n",
		"violation, scenario hangs":   "failing: [1]\n",
		"checks fail, cleanup hangs":  "failing: [1]\n",
		"nothing fails":               "failing: []\n",
	} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "report.json")
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperFailingTrial$")
			child.Env = append(os.Environ(), failingTrialEnv+"="+mode+"="+path)
			output, err := child.CombinedOutput()
			if failed := err != nil; failed != (mode != "nothing fails") {
				t.Errorf("helper ended with %v", err)
			}
			if !strings.Contains(string(output), want) {
				t.Errorf("output lacks %q:\n%s", want, output)
			}
		})
	}
}
