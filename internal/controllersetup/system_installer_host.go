package controllersetup

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// SystemInstallerHost performs the installer's host operations with the
// Debian tools: getent, useradd, userdel, stat, chown and systemctl.
type SystemInstallerHost struct{}

// EnsureServiceAccount validates an existing service account or creates it,
// and reports whether it created the account.
func (SystemInstallerHost) EnsureServiceAccount(ctx context.Context, name, home string) (bool, error) {
	output, err := exec.CommandContext(ctx, "getent", "passwd", name).Output()
	if err == nil {
		return false, checkExistingServiceAccount(ctx, name, home, string(output))
	}
	command := exec.CommandContext(ctx, "useradd", "--system", "--user-group", "--home-dir", home, "--shell", "/usr/sbin/nologin", name)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Run(); err != nil {
		return false, errors.New("create controller service account")
	}
	return true, nil
}

func checkExistingServiceAccount(ctx context.Context, name, home, passwd string) error {
	gid, err := serviceAccountGroupID(name, home, passwd)
	if err != nil {
		return err
	}
	groupOutput, err := exec.CommandContext(ctx, "getent", "group", name).Output()
	if err != nil {
		return errors.New("existing service account group is unavailable")
	}
	groupFields := strings.Split(strings.TrimSpace(string(groupOutput)), ":")
	if len(groupFields) < 3 || groupFields[0] != name || groupFields[2] != gid {
		return errors.New("existing service account group does not match")
	}
	return nil
}

// serviceAccountGroupID checks a passwd entry for the controller's
// non-root, no-login service account and returns its primary group ID.
func serviceAccountGroupID(name, home, passwd string) (string, error) {
	fields := strings.Split(strings.TrimSpace(passwd), ":")
	if len(fields) != 7 || fields[0] != name || fields[5] != home || fields[6] != "/usr/sbin/nologin" {
		return "", errors.New("existing service account has unexpected identity")
	}
	uid, err := strconv.Atoi(fields[2])
	if err != nil || uid == 0 {
		return "", errors.New("existing service account has invalid UID")
	}
	return fields[3], nil
}

// RemoveServiceAccount deletes a service account that a failed apply
// created. It keeps the home directory: that is the state directory, which
// the install journal removes itself, and only if this apply created it.
func (SystemInstallerHost) RemoveServiceAccount(ctx context.Context, name string) error {
	if !accountNamePattern.MatchString(name) {
		return errors.New("invalid service account name")
	}
	command := exec.CommandContext(ctx, "userdel", "--", name)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Run(); err != nil {
		return errors.New("remove controller service account")
	}
	return nil
}

// Ownership reports the owner and group names of path, without following a
// symlink. A path whose owner or group has no valid account name is refused,
// because the installer could not restore it with Chown.
func (SystemInstallerHost) Ownership(ctx context.Context, path string) (string, string, error) {
	output, err := exec.CommandContext(ctx, "stat", "--format=%U:%G", "--", path).Output()
	if err != nil {
		return "", "", errors.New("read installation path ownership")
	}
	owner, group, found := strings.Cut(strings.TrimSpace(string(output)), ":")
	if !found || !validOwnership(owner, group) {
		return "", "", errors.New("installation path owner or group has no valid account name")
	}
	return owner, group, nil
}

func validOwnership(owner, group string) bool {
	return accountNamePattern.MatchString(owner) && accountNamePattern.MatchString(group)
}

func (SystemInstallerHost) Chown(ctx context.Context, path, owner, group string) error {
	if !validOwnership(owner, group) {
		return errors.New("invalid installation file owner or group")
	}
	command := exec.CommandContext(ctx, "chown", "--", owner+":"+group, path)
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Run(); err != nil {
		return errors.New("set controller file ownership")
	}
	return nil
}

func (SystemInstallerHost) DaemonReload(ctx context.Context) error {
	command := exec.CommandContext(ctx, "systemctl", "daemon-reload")
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Run(); err != nil {
		return errors.New("reload systemd unit files")
	}
	return nil
}
