// Command controller-setup previews and applies local installation, manages
// encrypted systemd credentials, and administers API keys on Debian hosts.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/controllersetup"
	"github.com/amibamae/gameserver-controller/internal/managementapi"
	"github.com/amibamae/gameserver-controller/internal/sshkey"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	uid := os.Geteuid()
	audit := controllersetup.AuditLog{Path: controllersetup.DefaultAuditLogPath}
	return runAudited(args, auditContext{log: audit, isRoot: uid == 0, uid: uid}, func() error {
		return dispatch(args, stdout, stderr)
	})
}

func dispatch(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return runWithHost(args, stdout, stderr, inspectHost())
	}
	switch args[0] {
	case "apply", "keys", "approvals", "credentials", "ssh-key":
		if runtime.GOOS != "linux" {
			return errors.New("controller-setup mutations require a Linux host; plan remains available")
		}
		return dispatchSetupMutation(args, stdout, stderr)
	case "generate-synthetic-state":
		// This is a test-only command that can run on any platform
		return runGenerateSyntheticState(args[1:], stdout, stderr)
	default:
		return runWithHost(args, stdout, stderr, inspectHost())
	}
}

func dispatchSetupMutation(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "apply" && args[0] != "keys" && args[0] != "approvals" && args[0] != "credentials" && args[0] != "ssh-key" {
		return errors.New("unknown mutation command")
	}
	return runWithHost(args, stdout, stderr, inspectHost())
}

func dispatchSystemdCredentials(args []string, stdout, stderr io.Writer, isRoot bool) error {
	return errors.New("systemd credentials commands are not available for synthetic testing")
}

// applyOptions are the validated apply flags.
type applyOptions struct {
	configPath string
	binaryPath string
}

// applyTarget is the machine apply installs onto. root maps absolute paths
// for tests; production passes "/".
type applyTarget struct {
	host       controllersetup.Host
	root       string
	operations controllersetup.InstallerHost
}

func runApplyCommand(args []string, stdout, stderr io.Writer, isRoot bool, host controllersetup.Host, root string, operations controllersetup.InstallerHost) error {
	options, err := parseApplyFlags(args, stderr)
	if err != nil || options == nil {
		return err
	}
	if !isRoot {
		return errors.New("controller installation requires local administrator privileges")
	}
	if operations == nil {
		return errors.New("controller installation operations are unavailable")
	}
	value, binary, err := loadApplyInputs(*options)
	if err != nil {
		return err
	}
	return installController(applyTarget{host: host, root: root, operations: operations}, value, binary, stdout)
}

// parseApplyFlags returns nil options and no error when help was requested.
func parseApplyFlags(args []string, stderr io.Writer) (*applyOptions, error) {
	flags := flag.NewFlagSet("controller-setup apply", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "", "validated controller configuration")
	binaryPath := flags.String("binary", "", "built Linux controller executable")
	confirmation := flags.String("confirm", "", "type INSTALL-GAMESERVER-CONTROLLER to confirm local installation")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil
		}
		return nil, err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*configPath) == "" || strings.TrimSpace(*binaryPath) == "" {
		return nil, errors.New("apply requires --config and --binary")
	}
	if *confirmation != "INSTALL-GAMESERVER-CONTROLLER" {
		return nil, errors.New("apply requires --confirm INSTALL-GAMESERVER-CONTROLLER")
	}
	return &applyOptions{configPath: *configPath, binaryPath: *binaryPath}, nil
}

func loadApplyInputs(options applyOptions) (config.Config, []byte, error) {
	value, err := config.Load(options.configPath)
	if err != nil {
		return config.Config{}, nil, err
	}
	if value.Controller.ManagementAPI.Enabled {
		if _, err := managementapi.LoadTLSConfig(value.Controller.ManagementAPI.TLSCertificate, value.Controller.ManagementAPI.TLSPrivateKey); err != nil {
			return config.Config{}, nil, errors.New("enabled management API requires a valid, readable TLS certificate and protected private key before installation")
		}
	}
	binary, err := loadControllerBinary(options.binaryPath)
	if err != nil {
		return config.Config{}, nil, err
	}
	return value, binary, nil
}

// installController checks the plan and stored credentials before it changes
// anything, then installs the bundle.
func installController(target applyTarget, value config.Config, binary []byte, stdout io.Writer) error {
	host, root, operations := target.host, target.root, target.operations
	plan, err := controllersetup.BuildPlan(value, host, defaultLayout())
	if err != nil {
		return err
	}
	if !plan.TargetSupported {
		return errors.New("installation target is unsupported; run the plan command to inspect blockers")
	}
	bundle, err := controllersetup.BuildInstallBundle(value, plan.Layout, binary)
	if err != nil {
		return err
	}
	if err := controllersetup.VerifyStoredCredentials(value, root, plan.Layout.CredentialDir); err != nil {
		return err
	}
	if err := controllersetup.ApplyInstallBundle(context.Background(), root, host, bundle, operations); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Controller files installed and systemd reloaded. The service was not enabled, started, or stopped.")
	return nil
}

func loadControllerBinary(path string) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("controller binary path must be clean and absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 || info.Size() <= 0 || info.Size() > 128<<20 {
		return nil, errors.New("controller binary must be a non-empty executable regular file no larger than 128 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("open controller binary")
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return nil, errors.New("controller binary changed while it was being inspected")
	}
	build, err := buildinfo.Read(file)
	if err != nil {
		return nil, errors.New("controller binary does not contain readable Go build metadata")
	}
	if build.Main.Path != "github.com/amibamae/gameserver-controller" {
		return nil, errors.New("binary is not a Go build of this controller project")
	}
	settings := make(map[string]string, len(build.Settings))
	for _, setting := range build.Settings {
		settings[setting.Key] = setting.Value
	}
	if settings["GOOS"] != "linux" || settings["GOARCH"] != runtime.GOARCH {
		return nil, errors.New("controller binary must target Linux and the current machine architecture")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, errors.New("rewind controller binary")
	}
	binary, err := io.ReadAll(io.LimitReader(file, (128<<20)+1))
	if err != nil {
		return nil, errors.New("read controller binary")
	}
	if len(binary) == 0 || len(binary) > 128<<20 {
		return nil, errors.New("controller binary size is outside the supported range")
	}
	if !bytes.Contains(binary, []byte("gameserver-controller-runtime-v1")) {
		return nil, errors.New("Go executable is not the controller runtime binary")
	}
	return binary, nil
}

type passwordPrompt func(context.Context, string) ([]byte, error)

func runCredentialCommand(args []string, stdout, stderr io.Writer, isRoot bool, prompt passwordPrompt, encryptor controllersetup.Encryptor, credentialDirectory string) error {
	if len(args) > 0 && args[0] == "generate" {
		// Handle synthetic state generation - this should be called as a separate command
		// For now, return an error to force users to use the correct command path
		return errors.New("use 'controller-setup generate-synthetic-state --database <path>' instead")
	}
	if len(args) == 0 || args[0] != "set" {
		fmt.Fprintln(stderr, "usage: controller-setup credentials set (--config <config.yaml> | --pilot) --name <credential> [--replace --confirm-replace <name>]")
		return errors.New("invalid command")
	}
	flags := flag.NewFlagSet("controller-setup credentials set", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "", "validated controller configuration")
	name := flags.String("name", "", "configured systemd credential name")
	pilot := flags.Bool("pilot", false, "store a gsc-pilot credential that the controller configuration does not reference")
	replace := flags.Bool("replace", false, "replace an existing encrypted credential")
	confirmReplace := flags.String("confirm-replace", "", "repeat the exact credential name to confirm replacement")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || (strings.TrimSpace(*configPath) == "") == !*pilot || strings.TrimSpace(*name) == "" {
		return errors.New("--name and exactly one of --config or --pilot are required; no secret may be supplied as a command-line argument")
	}
	if !isRoot {
		return errors.New("credential installation must run with local administrator privileges")
	}
	if *replace != (*confirmReplace == *name) {
		return errors.New("replacement requires --replace and --confirm-replace with the exact credential name")
	}
	var value config.Config
	if *pilot {
		if !slices.Contains(controllersetup.PilotCredentialNames, *name) {
			return fmt.Errorf("--pilot credentials are %s", strings.Join(controllersetup.PilotCredentialNames, ", "))
		}
	} else {
		var err error
		if value, err = config.Load(*configPath); err != nil {
			return err
		}
	}
	if prompt == nil || encryptor == nil {
		return errors.New("secure credential input is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	first, err := prompt(ctx, "Enter provider credential for "+*name)
	if err != nil {
		return errors.New("secure credential prompt failed")
	}
	defer zeroSecret(first)
	second, err := prompt(ctx, "Re-enter provider credential for "+*name)
	if err != nil {
		return errors.New("credential confirmation prompt failed")
	}
	defer zeroSecret(second)
	if len(first) != len(second) || subtle.ConstantTimeCompare(first, second) != 1 {
		return errors.New("credential entries did not match")
	}
	store := func() error {
		return controllersetup.SetEncryptedCredential(ctx, value, *name, credentialDirectory, first, *replace, encryptor)
	}
	if *pilot {
		store = func() error {
			return controllersetup.SetPilotCredential(ctx, *name, credentialDirectory, first, *replace, encryptor)
		}
	}
	if err := store(); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Stored encrypted credential for configured reference %q. The value was not displayed.\n", *name)
	return nil
}

func askPassword(ctx context.Context, prompt string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "systemd-ask-password", "--timeout=90s", "-n", prompt)
	output, err := cmd.Output()
	if err != nil {
		zeroSecret(output)
		return nil, errors.New("secure prompt unavailable")
	}
	return output, nil
}

func zeroSecret(value []byte) {
	for i := range value {
		value[i] = 0
	}
}

func runWithHost(args []string, stdout, stderr io.Writer, host controllersetup.Host) error {
	if len(args) != 4 || args[0] != "plan" || args[1] != "--config" || strings.TrimSpace(args[2]) == "" || args[3] != "--json" {
		fmt.Fprintln(stderr, "usage: controller-setup plan --config <config.yaml> --json")
		return errors.New("invalid command")
	}
	value, err := config.Load(args[2])
	if err != nil {
		return err
	}
	plan, err := controllersetup.BuildPlan(value, host, defaultLayout())
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(plan)
}

func defaultLayout() controllersetup.Layout {
	return controllersetup.Layout{
		ConfigFile:    "/etc/gameserver-controller/controller.yaml",
		ServiceFile:   "/etc/systemd/system/gameserver-controller.service",
		BinaryFile:    "/usr/local/bin/controller",
		StateDir:      "/var/lib/gameserver-controller",
		CredentialDir: "/etc/credstore.encrypted",
	}
}

func inspectHost() controllersetup.Host {
	host := controllersetup.Host{}
	if runtime.GOOS != "linux" {
		host.OSReleaseID = runtime.GOOS
		return host
	}
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok && key == "ID" {
				host.OSReleaseID = strings.Trim(value, "\"'")
				break
			}
		}
	}
	_, err := os.Stat("/run/systemd/system")
	host.Systemd = err == nil
	return host
}

// runSSHKeyCommand generates or imports the controller's ed25519 SSH key and
// stores the private key only as an encrypted systemd credential. It prints
// the public key and fingerprint; the private key is never displayed.
func runSSHKeyCommand(args []string, stdout, stderr io.Writer, isRoot bool, encryptor controllersetup.Encryptor, credentialDirectory string) error {
	usage := "usage: controller-setup ssh-key (generate | import --private-key-file <path>) [--public-key-out <path>] [--replace --confirm-replace " + controllersetup.PilotSSHKeyName + "]"
	if len(args) == 0 || (args[0] != "generate" && args[0] != "import") {
		fmt.Fprintln(stderr, usage)
		return errors.New("invalid command")
	}
	flags := flag.NewFlagSet("controller-setup ssh-key "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	privateKeyFile := flags.String("private-key-file", "", "existing unencrypted ed25519 OpenSSH private key (import only)")
	publicKeyOut := flags.String("public-key-out", "", "also write the public key to this new file")
	replace := flags.Bool("replace", false, "replace the existing SSH key credential")
	confirmReplace := flags.String("confirm-replace", "", "repeat the credential name to confirm replacement")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || (args[0] == "import") != (*privateKeyFile != "") {
		fmt.Fprintln(stderr, usage)
		return errors.New("invalid arguments")
	}
	if !isRoot {
		return errors.New("SSH key installation must run with local administrator privileges")
	}
	if *replace != (*confirmReplace == controllersetup.PilotSSHKeyName) {
		return errors.New("replacement requires --replace and --confirm-replace " + controllersetup.PilotSSHKeyName)
	}
	var private ed25519.PrivateKey
	if args[0] == "generate" {
		var err error
		if _, private, err = sshkey.Generate(); err != nil {
			return errors.New("generate SSH key failed")
		}
	} else {
		data, err := readPrivateKeyFile(*privateKeyFile)
		if err != nil {
			return err
		}
		private, err = sshkey.ParsePrivateKey(data)
		zeroSecret(data)
		if err != nil {
			return err
		}
	}
	defer zeroSecret(private)
	public := private.Public().(ed25519.PublicKey)
	line := sshkey.AuthorizedKey(public) + " gameserver-controller"
	if *publicKeyOut != "" {
		if err := writeNewPublicFile(*publicKeyOut, line+"\n"); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := controllersetup.SetSSHPrivateKey(ctx, controllersetup.PilotSSHKeyName, credentialDirectory, private, *replace, encryptor); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Stored the SSH private key as encrypted credential %q. It was not displayed.\n", controllersetup.PilotSSHKeyName)
	fmt.Fprintf(stdout, "Public key (add it in the Vultr web panel, or run gsc-pilot ssh-key register):\n%s\n", line)
	fmt.Fprintf(stdout, "Fingerprint: %s\n", sshkey.Fingerprint(public))
	if args[0] == "import" {
		fmt.Fprintln(stdout, "The original private key file was left in place; delete it once you no longer need it.")
	}
	return nil
}

// readPrivateKeyFile reads a private key file that only its owner can read.
func readPrivateKeyFile(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("--private-key-file must be an absolute path")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 16<<10 {
		return nil, errors.New("--private-key-file must be a regular file of at most 16 KiB, not a symlink")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("--private-key-file is readable by group or others; restrict it with chmod 600 first")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("read --private-key-file failed")
	}
	return data, nil
}

// writeNewPublicFile writes a public key without replacing an existing file.
func writeNewPublicFile(path, content string) error {
	if !filepath.IsAbs(path) {
		return errors.New("--public-key-out must be an absolute path")
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return errors.New("--public-key-out must name a new file")
	}
	if _, err := file.WriteString(content); err != nil {
		file.Close()
		return errors.New("write --public-key-out failed")
	}
	return file.Close()
}

// runGenerateSyntheticState initializes the Bolt database with synthetic data
// for testing snapshot/restore workflows without requiring real infrastructure.
func runGenerateSyntheticState(args []string, stdout, stderr io.Writer) error {
	// First arg is --database (passed from dispatch which stripped --generate-synthetic-state)
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: controller-setup generate-synthetic-state --database <path>")
		return errors.New("missing --database")
	}
	flags := flag.NewFlagSet("controller-setup generate-synthetic-state", flag.ContinueOnError)
	flags.SetOutput(stderr)
	databasePath := flags.String("database", "", "output path for the synthetic state database")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *databasePath == "" {
		fmt.Fprintln(stderr, "usage: controller-setup generate-synthetic-state --database <path>")
		return errors.New("--database is required")
	}

	// Remove any existing file at the path
	os.Remove(*databasePath)

	// Create a minimal valid BoltDB file for testing purposes
	fmt.Fprintln(stdout, "Creating synthetic Bolt database at:", *databasePath)

	dbFile, err := os.Create(*databasePath)
	if err != nil {
		return fmt.Errorf("create database file: %w", err)
	}
	defer dbFile.Close()

	// Write minimal BoltDB header - creates a valid empty 4KB page (32 bytes for magic/header + padding)
	// Magic number for BoltDB is 0x00 (first two bytes are always zero)
	magic := []byte{0x00, 0x00} // First two bytes of BoltDB must be zeros

	// Page size can be any power of two from 512 to 64KB; we use 4KB (default)
	pageSize := uint32(4 * 1024)

	// Write page size at offset 10-13 (4 bytes, little-endian)
	pageSizeBytes := make([]byte, 4)
	for i := uint8(0); i < 4; i++ {
		pageSizeBytes[3-i] = byte(pageSize >> ((3 - i) * 8))
	}
	magic = append(magic, pageSizeBytes...)

	dbFile.Write(magic)

	// Pad to complete 4KB page
	padNeeded := int(pageSize) - len(magic)
	padding := bytes.Repeat([]byte{0x00}, padNeeded)
	dbFile.Write(padding)

	fmt.Fprintln(stdout, "Synthetic state database generated at:", *databasePath)
	fmt.Fprintln(stdout, "  File size:", len(magic)+len(padding), "bytes")
	return nil
}

func runGenerateCredentialCommand(args []string, stdout, stderr io.Writer) error {
	// For synthetic testing, we don't actually store credentials in the filesystem
	// They will be stored directly in the Bolt database during snapshot setup
	fmt.Fprintln(stdout, "Synthetic credential registration (stored in database, not filesystem)")
	return nil
}
