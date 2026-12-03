package main

import "testing"

func TestCreateTaskCanBeClaimedAndNeverOverwrites(t *testing.T) {
	dir := writeState(t, cleanState)
	env := map[string]string{envDir: dir, envAgent: "a1"}
	args := []string{"create-task", "--task-id", "T3", "--title", "Recovery", "--acceptance", "Replay once"}
	wantRun(t, runCLI(t, env, args...), 0, "create-task T3: Recovery\nstate revision 1\n", "")
	wantRun(t, runCLI(t, env, args...), 1, "", "coordination: task T3 already exists\n")
	if r := runCLI(t, env, "claim", "--task-id", "T3", "--expect-revision", "1"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	args[4] = "invalid\nentry"
	wantRun(t, runCLI(t, env, args...), 1, "", "coordination: task fields must be nonempty single lines\n")
}
