package controllerruntime

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/config"
)

func TestProcessExecutableValidation(t *testing.T) {
	fixture := newFixture(t)
	value := fixture.load(t, fixture.configText("execution.local"))
	if err := Validate(value); err != nil {
		t.Fatalf("validate running test executable %q: %v", fixture.executable, err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "not-executable.txt"), []byte("test fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{dir, filepath.Join(dir, "missing.exe"), filepath.Join(dir, "not-executable.txt")}
	if runtime.GOOS == "windows" {
		// A real .exe passed validation above. Do not mistake a command script
		// for a native executable or let startup select an appended extension.
		script := filepath.Join(dir, "adapter.cmd")
		if err := os.WriteFile(script, []byte("@exit /b 0\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, script)
	}
	settings, ok := config.SettingsOf[*ProcessSettings](value.Adapters[2])
	if !ok {
		t.Fatal("fixture has no execution process profile")
	}
	for _, path := range paths {
		settings.Path = path
		const want = "adapter configuration is invalid:\n - adapter execution.local: process.path is not an executable file"
		if err := Validate(value); err == nil || err.Error() != want {
			t.Errorf("validate %q = %v, want %q", path, err, want)
		}
	}
}
