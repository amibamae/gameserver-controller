// Package stagingsystemd verifies a pinned stopped service on a staging guest.
package stagingsystemd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	systemctlPath  = "/usr/bin/systemctl"
	showTimeout    = 5 * time.Second
	maxShowOutput  = 8 << 10
	showProperties = "Id,LoadState,ActiveState,SubState,MainPID,ControlPID,NeedDaemonReload,Job,Description,WorkingDirectory"
)

var (
	unitName           = regexp.MustCompile("^[A-Za-z0-9_]([A-Za-z0-9_.:-]|\\\\x[0-9A-Fa-f]{2})*(@([A-Za-z0-9_.:-]|\\\\x[0-9A-Fa-f]{2})+)?\\.service$")
	errShowOutputLimit = errors.New("systemd observation exceeds the output limit")
)

// Config pins one loaded service, its release label, and its working directory.
type Config struct {
	UnitID           string
	ReleaseID        string
	WorkingDirectory string
}

// Observer reads one service from the guest's local system manager.
type Observer struct {
	config   Config
	readUnit func(context.Context, string) ([]byte, error)
}

// New validates the pins without running systemctl or reading the host.
func New(config Config) (*Observer, error) {
	switch {
	case len(config.UnitID) > 255 || !unitName.MatchString(config.UnitID):
		return nil, errors.New("systemd observation requires a concrete service unit name")
	case !validPinText(config.ReleaseID, 200):
		return nil, errors.New("systemd observation requires a valid release ID")
	case !validWorkingDirectory(config.WorkingDirectory):
		return nil, errors.New("systemd observation requires a canonical absolute staging working directory")
	default:
		return &Observer{config: config, readUnit: readSystemdUnit}, nil
	}
}

func validPinText(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit || !utf8.ValidString(value) {
		return false
	}
	return strings.TrimSpace(value) == value && strings.IndexFunc(value, unicode.IsControl) < 0
}

func validWorkingDirectory(value string) bool {
	if !validPinText(value, 4095) || !path.IsAbs(value) || strings.Contains(value, "\\") {
		return false
	}
	return value != "/" && path.Clean(value) == value
}

// Observe confirms a point-in-time stopped state for the pinned unit. The
// release label and working directory describe the loaded configuration.
func (o *Observer) Observe(ctx context.Context) error {
	if ctx == nil {
		return errors.New("systemd observation requires a context")
	}
	ctx, cancel := context.WithTimeout(ctx, showTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}

	output, readErr := o.readUnit(ctx, o.config.UnitID)
	if err := ctx.Err(); err != nil {
		return err
	}
	if readErr != nil {
		return errors.New("could not read the pinned systemd service")
	}
	properties, err := parseShowOutput(output)
	if err != nil {
		return err
	}
	return o.config.checkProperties(properties)
}

func readSystemdUnit(ctx context.Context, unit string) ([]byte, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("the systemd observer requires Linux")
	}
	cmd := showCommand(ctx, unit)
	output := &showOutput{}
	cmd.Stdout = output
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return output.buffer.Bytes(), nil
}

func showCommand(ctx context.Context, unit string) *exec.Cmd {
	// The unit is a single validated argument and never reaches a shell.
	cmd := exec.CommandContext(ctx, systemctlPath, "--system", "--no-pager", "--no-ask-password",
		"--all", "--property="+showProperties, "show", "--", unit)
	cmd.Dir = "/"
	cmd.Env = []string{"LC_ALL=C"}
	cmd.WaitDelay = time.Second
	return cmd
}

type showOutput struct {
	buffer bytes.Buffer
}

func (w *showOutput) Write(data []byte) (int, error) {
	if len(data) > maxShowOutput-w.buffer.Len() {
		return 0, errShowOutputLimit
	}
	return w.buffer.Write(data)
}

func parseShowOutput(output []byte) (map[string]string, error) {
	if len(output) > maxShowOutput {
		return nil, errShowOutputLimit
	}
	props := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return nil, errors.New("systemd observation contains a malformed property")
		}
		if _, duplicate := props[key]; duplicate {
			return nil, errors.New("systemd observation contains a duplicate property")
		}
		props[key] = value
	}
	return props, nil
}

func (c Config) checkProperties(props map[string]string) error {
	const stopped = "the pinned systemd service is not fully stopped"
	checks := []struct {
		key, want, mismatch string
	}{
		{"Id", c.UnitID, "systemd observation does not match the pinned service unit"},
		{"LoadState", "loaded", "the pinned systemd service is not loaded"},
		{"ActiveState", "inactive", stopped},
		{"SubState", "dead", stopped},
		{"MainPID", "0", stopped},
		{"ControlPID", "0", stopped},
		{"NeedDaemonReload", "no", "the pinned systemd service requires a manager reload"},
		// systemctl show --all renders a zero unit Job identifier as an
		// empty Job property and prints a positive identifier otherwise.
		{"Job", "", "the pinned systemd service has a pending job or an unknown job state"},
		{"Description", "GSC staging release " + c.ReleaseID, "systemd observation does not match the pinned release label"},
		{"WorkingDirectory", c.WorkingDirectory, "systemd observation does not match the pinned working directory"},
	}
	if len(props) != len(checks) {
		return errors.New("systemd observation did not return the exact property set")
	}
	for _, check := range checks {
		value, ok := props[check.key]
		if !ok {
			return errors.New("systemd observation did not return the exact property set")
		}
		if value != check.want {
			return errors.New(check.mismatch)
		}
	}
	return nil
}
