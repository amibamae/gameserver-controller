package bootstrap

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestBootstrapDisablesInPlaceWasabiMirroring(t *testing.T) {
	rendered := renderedForTest(t)
	script := between(t, rendered, "cat > /usr/local/sbin/minecraft-sync.sh <<'EOF_SYNC'\n", "\nEOF_SYNC\n") + "\n"
	if strings.Contains(rendered, "rclone sync") || strings.Contains(rendered, "NOPASSWD: /usr/local/sbin/minecraft-sync.sh") {
		t.Fatal("bootstrap still exposes the legacy Wasabi mirror")
	}
	restore := between(t, rendered, "cat > /usr/local/sbin/minecraft-restore.sh <<'EOF_RESTORE'\n", "\nEOF_RESTORE\n")
	if !strings.Contains(restore, "\"$WASABI_REMOTE\" \\\n    \"$MINECRAFT_DIR\"") {
		t.Fatal("bootstrap must still read from its restore seed")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	// Any use of rclone would return 77. Never launch a real provider call.
	output, err := exec.Command("bash", "-c", "rclone() { exit 77; }\n"+script).CombinedOutput()
	var exit *exec.ExitError
	const refusal = "ERROR: in-place Wasabi mirroring is disabled. Submit a versioned backup for controller verification.\n"
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || string(output) != refusal {
		t.Fatalf("legacy sync returned %v and %q, want exit 1 and %q", err, output, refusal)
	}
	lintShell(t, "minecraft-sync.sh", script, shellLinters)
}
