package stagingsystemd

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

const stoppedUnit = "Id=paper-staging.service\n" +
	"LoadState=loaded\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlPID=0\n" +
	"NeedDaemonReload=no\nJob=\nDescription=GSC staging release paper-1.21.1\n" +
	"WorkingDirectory=/srv/gsc/staging/paper\n"

func stagingUnitSpec() Config {
	return Config{
		UnitID: "paper-staging.service", ReleaseID: "paper-1.21.1",
		WorkingDirectory: "/srv/gsc/staging/paper",
	}
}

func TestNewObserverRejectsInvalidPins(t *testing.T) {
	const (
		unit      = "systemd observation requires a concrete service unit name"
		release   = "systemd observation requires a valid release ID"
		directory = "systemd observation requires a canonical absolute staging working directory"
	)
	cases := []struct {
		name, want string
		change     func(*Config)
	}{
		{"option", unit, func(c *Config) { c.UnitID = "--user.service" }},
		{"glob", unit, func(c *Config) { c.UnitID = "paper*.service" }},
		{"path", unit, func(c *Config) { c.UnitID = "/paper.service" }},
		{"template", unit, func(c *Config) { c.UnitID = "paper@.service" }},
		{"multiple instances", unit, func(c *Config) { c.UnitID = "paper@a@b.service" }},
		{"other unit type", unit, func(c *Config) { c.UnitID = "paper.target" }},
		{"newline", unit, func(c *Config) { c.UnitID = "paper.service\n" }},
		{"overlong unit", unit, func(c *Config) { c.UnitID = strings.Repeat("a", 248) + ".service" }},
		{"empty release", release, func(c *Config) { c.ReleaseID = "" }},
		{"malformed release", release, func(c *Config) { c.ReleaseID = "\xff" }},
		{"overlong release", release, func(c *Config) { c.ReleaseID = strings.Repeat("é", 101) }},
		{"release control character", release, func(c *Config) { c.ReleaseID = "paper\nrelease" }},
		{"release padding", release, func(c *Config) { c.ReleaseID = "paper " }},
		{"root directory", directory, func(c *Config) { c.WorkingDirectory = "/" }},
		{"relative directory", directory, func(c *Config) { c.WorkingDirectory = "staging/paper" }},
		{"noncanonical directory", directory, func(c *Config) { c.WorkingDirectory = "/srv/../srv/paper" }},
		{"noncanonical separators", directory, func(c *Config) { c.WorkingDirectory = "/srv//paper" }},
		{"backslash", directory, func(c *Config) { c.WorkingDirectory = "/srv\\paper" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config := stagingUnitSpec()
			tc.change(&config)
			_, err := New(config)
			requireObserverError(t, err, tc.want)
		})
	}
}

func TestNewObserverAcceptsConcreteEscapedInstance(t *testing.T) {
	config := stagingUnitSpec()
	config.UnitID = "paper@stage\\x2d01.service"
	if _, err := New(config); err != nil {
		t.Fatal(err)
	}
}

func TestObserveReadsOnlyPinnedUnit(t *testing.T) {
	calls := 0
	o := newTestObserver(t, func(ctx context.Context, unit string) ([]byte, error) {
		calls++
		if unit != stagingUnitSpec().UnitID {
			t.Errorf("queried unexpected service %q", unit)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > showTimeout {
			t.Errorf("runner received no bounded deadline: %v", deadline)
		}
		return []byte(stoppedUnit), nil
	})
	if err := o.Observe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("observed unit %d times, want one", calls)
	}
}

func TestObserveRefusesAmbiguousOrMismatchedOutput(t *testing.T) {
	const inactive = "the pinned systemd service is not fully stopped"
	const shape = "systemd observation did not return the exact property set"
	cases := []struct {
		name, old, replacement, want string
	}{
		{"alias", "Id=paper-staging.service", "Id=other.service", "systemd observation does not match the pinned service unit"},
		{"missing unit", "LoadState=loaded", "LoadState=not-found", "the pinned systemd service is not loaded"},
		{"active", "ActiveState=inactive", "ActiveState=active", inactive},
		{"transitional", "SubState=dead", "SubState=stop-sigterm", inactive},
		{"main process", "MainPID=0", "MainPID=441", inactive},
		{"control process", "ControlPID=0", "ControlPID=442", inactive},
		{"reload pending", "NeedDaemonReload=no", "NeedDaemonReload=yes", "the pinned systemd service requires a manager reload"},
		{"scheduled job", "Job=", "Job=123", "the pinned systemd service has a pending job or an unknown job state"},
		{"unknown job", "Job=", "Job=[unprintable]", "the pinned systemd service has a pending job or an unknown job state"},
		{"other release", "release paper-1.21.1", "release paper-1.21.2", "systemd observation does not match the pinned release label"},
		{"other working directory", "/srv/gsc/staging/paper", "/srv/other/paper", "systemd observation does not match the pinned working directory"},
		{"missing property", "Job=\n", "", shape},
		{"replacement property", "Job=", "Other=", shape},
		{"extra property", "Job=", "Job=\nOther=no", shape},
		{"duplicate property", "Job=", "Job=\nJob=", "systemd observation contains a duplicate property"},
		{"malformed property", "Job=", "Job", "systemd observation contains a malformed property"},
		{"empty property key", "Job=", "=job", "systemd observation contains a malformed property"},
		{"oversized property", "Job=", "Job=" + strings.Repeat("A", maxShowOutput), "systemd observation exceeds the output limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := newTestObserver(t, func(context.Context, string) ([]byte, error) {
				return []byte(strings.Replace(stoppedUnit, tc.old, tc.replacement, 1)), nil
			})
			requireObserverError(t, o.Observe(t.Context()), tc.want)
		})
	}
}

func TestObserverRedactsProcessErrors(t *testing.T) {
	o := newTestObserver(t, func(context.Context, string) ([]byte, error) {
		return []byte(stoppedUnit), errors.New("sensitive runner detail")
	})
	requireObserverError(t, o.Observe(t.Context()), "could not read the pinned systemd service")
}

func TestObserverRefusesMissingOrCancelledContext(t *testing.T) {
	o := newTestObserver(t, func(context.Context, string) ([]byte, error) {
		t.Fatal("runner was called without a live context")
		return nil, errors.New("unreachable")
	})
	requireObserverError(t, o.Observe(nil), "systemd observation requires a context")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	requireObserverError(t, o.Observe(ctx), context.Canceled.Error())
}

func TestObserverDiscardsResultAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o := newTestObserver(t, func(context.Context, string) ([]byte, error) {
		cancel()
		return []byte(stoppedUnit), nil
	})
	requireObserverError(t, o.Observe(ctx), context.Canceled.Error())
}

func TestShowCommandUsesFixedReadOnlyInvocation(t *testing.T) {
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path=/tmp/non-production-fixture")
	t.Setenv("SYSTEMD_PAGER", "ignored")
	t.Setenv("SYSTEMD_BUS_TIMEOUT", "ignored")
	cmd := showCommand(t.Context(), stagingUnitSpec().UnitID)
	want := []string{
		"/usr/bin/systemctl", "--system", "--no-pager", "--no-ask-password", "--all",
		"--property=Id,LoadState,ActiveState,SubState,MainPID,ControlPID,NeedDaemonReload,Job,Description,WorkingDirectory",
		"show", "--", "paper-staging.service",
	}
	if cmd.Path != want[0] || !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("unexpected systemctl invocation: %v", cmd.Args)
	}
	if !reflect.DeepEqual(cmd.Env, []string{"LC_ALL=C"}) || cmd.Dir != "/" || cmd.WaitDelay != time.Second {
		t.Fatal("systemctl command must use a minimal environment and bounded wait")
	}
}

func TestShowOutputIsBounded(t *testing.T) {
	w := &showOutput{}
	n, err := w.Write(bytes.Repeat([]byte{'x'}, maxShowOutput))
	if n != maxShowOutput || err != nil {
		t.Fatalf("in-limit write returned %d, %v", n, err)
	}
	n, err = w.Write([]byte("extra"))
	if n != 0 || !errors.Is(err, errShowOutputLimit) || w.buffer.Len() != maxShowOutput {
		t.Fatalf("overflow returned %d, %v with %d stored bytes", n, err, w.buffer.Len())
	}
}

func TestReadSystemdUnitRejectsNonLinux(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("non-Linux guard only")
	}
	_, err := readSystemdUnit(t.Context(), stagingUnitSpec().UnitID)
	requireObserverError(t, err, "the systemd observer requires Linux")
}

func newTestObserver(t *testing.T, reader func(context.Context, string) ([]byte, error)) *Observer {
	t.Helper()
	o, err := New(stagingUnitSpec())
	if err != nil {
		t.Fatal(err)
	}
	o.readUnit = reader
	return o
}

func requireObserverError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("unexpected error: got %v, want %q", err, want)
	}
}
