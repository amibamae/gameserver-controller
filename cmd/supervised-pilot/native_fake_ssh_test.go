package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const nativeFakeSSHMarker = "GSC_TEST_NATIVE_FAKE_SSH"

func TestMain(m *testing.M) {
	if os.Getenv(nativeFakeSSHMarker) == "1" && isNativeFakeSSHName(filepath.Base(os.Args[0])) {
		os.Exit(nativeFakeSSH(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func isNativeFakeSSHName(name string) bool {
	return strings.EqualFold(name, "ssh") || strings.EqualFold(name, "ssh.exe")
}

func installNativeFakeSSH(t *testing.T) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	name := "ssh"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dir := t.TempDir()
	target := filepath.Join(dir, name)
	if err := os.WriteFile(target, executable, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(nativeFakeSSHMarker, "1")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	resolved, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatal(err)
	}
	if resolved != target {
		t.Fatalf("SSH fixture resolved %q, want the test-only executable %q", resolved, target)
	}
}

func nativeFakeSSH(args []string) int {
	if err := appendNativeFakeSSHCall(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 65
	}
	if len(args) == 0 {
		return 64
	}
	switch command := args[len(args)-1]; {
	case strings.HasPrefix(command, "sudo -n systemctl show "):
		if err := printNativeFakeSSHState(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 65
		}
	case command == "sudo -n systemctl start --wait minecraft-backup.service":
		if os.Getenv("FAIL_START") == "1" {
			fmt.Fprintln(os.Stderr, "simulated remote error")
			return 7
		}
	default:
		fmt.Fprintln(os.Stderr, "unexpected SSH command")
		return 64
	}
	return 0
}

func appendNativeFakeSSHCall(args []string) error {
	file, err := os.OpenFile(os.Getenv("SSH_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, strings.Join(args, " "))
	return errors.Join(err, file.Close())
}

func bumpNativeFakeSSHCount() (int, error) {
	path := os.Getenv("SHOW_COUNT_FILE")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	count := 1
	if err == nil {
		previous, err := strconv.Atoi(string(data))
		if err != nil {
			return 0, err
		}
		count = previous + 1
	}
	err = os.WriteFile(path, []byte(strconv.Itoa(count)), 0o600)
	return count, err
}

func printNativeFakeSSHState() error {
	count, err := bumpNativeFakeSSHCount()
	if err != nil {
		return err
	}
	invocation := os.Getenv("PRE_INVOCATION_ID")
	if count > 1 && os.Getenv("SAME_INVOCATION") != "1" {
		invocation = os.Getenv("POST_INVOCATION_ID")
	}
	if os.Getenv("FAIL_PREFLIGHT") == "1" {
		_, err := fmt.Printf("ActiveState=failed\nSubState=failed\nResult=failed\nExecMainStatus=1\nInvocationID=%s\n", invocation)
		return err
	}
	active := nativeFakeSSHStateValue("POST_ACTIVE_STATE", "inactive", count)
	sub := nativeFakeSSHStateValue("POST_SUB_STATE", "dead", count)
	result := nativeFakeSSHStateValue("POST_RESULT", "success", count)
	exitCode := nativeFakeSSHStateValue("POST_EXIT_CODE", "0", count)
	_, err = fmt.Printf("ActiveState=%s\nSubState=%s\nResult=%s\nExecMainStatus=%s\nInvocationID=%s\n", active, sub, result, exitCode, invocation)
	return err
}

func nativeFakeSSHStateValue(key, fallback string, count int) string {
	if value := os.Getenv(key); count > 1 && value != "" {
		return value
	}
	return fallback
}
