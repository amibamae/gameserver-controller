package controllerruntime

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

const killProbeEnv = "GSC_KILL_PROBE"

// TestHelperKillProbe is the child process of TestEndedByKill.
func TestHelperKillProbe(t *testing.T) {
	switch os.Getenv(killProbeEnv) {
	case "crash":
		panic("probe crashed by itself")
	case "wait":
		time.Sleep(time.Minute)
	}
}

// A controller that crashed by itself must not pass for a killed one.
func TestEndedByKillTellsAKillFromACrash(t *testing.T) {
	start := func(mode string) *exec.Cmd {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperKillProbe$")
		child.Env = append(os.Environ(), killProbeEnv+"="+mode)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		return child
	}
	crashed := start("crash")
	if err := crashed.Wait(); err == nil || endedByKill(crashed.ProcessState) {
		t.Errorf("crashed process: %v, taken for a killed one: %t", err, endedByKill(crashed.ProcessState))
	}
	killed := start("wait")
	if err := killed.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := killed.Wait(); err == nil || !endedByKill(killed.ProcessState) {
		t.Errorf("killed process: %v, recognized: %t", err, endedByKill(killed.ProcessState))
	}
	if endedByKill(nil) {
		t.Error("a process that was not waited for passed for a killed one")
	}
}
