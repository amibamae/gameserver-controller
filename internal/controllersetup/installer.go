package controllersetup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	targetpath "path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/amibamae/gameserver-controller/internal/config"
)

const (
	serviceAccount = "gameserver-controller"
)

var accountNamePattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)

type InstallFile struct {
	Path    string
	Mode    fs.FileMode
	Owner   string
	Group   string
	Content []byte
}

type InstallDirectory struct {
	Path  string
	Mode  fs.FileMode
	Owner string
	Group string
}

type InstallBundle struct {
	Files       []InstallFile
	Directories []InstallDirectory
	StateDir    string
}

// InstallerHost contains the few host operations that cannot be performed by
// writing files. Tests inject a fake; production calls the Debian tools.
type InstallerHost interface {
	// EnsureServiceAccount validates or creates the service account and
	// reports whether it created it.
	EnsureServiceAccount(ctx context.Context, name, home string) (bool, error)
	// RemoveServiceAccount deletes an account that a failed apply created.
	RemoveServiceAccount(ctx context.Context, name string) error
	// Ownership reports the owner and group names of an existing path.
	Ownership(ctx context.Context, path string) (string, string, error)
	Chown(ctx context.Context, path, owner, group string) error
	DaemonReload(ctx context.Context) error
}

// BuildInstallBundle renders the configuration, service unit, and controller
// executable without changing the host. Applying the bundle installs the unit
// but does not enable or start the service; the API listener is independently
// controlled by the validated configuration.
func BuildInstallBundle(value config.Config, layout Layout, controllerBinary []byte) (InstallBundle, error) {
	if err := config.Validate(value); err != nil {
		return InstallBundle{}, errors.New("controller configuration is invalid")
	}
	if len(controllerBinary) == 0 {
		return InstallBundle{}, errors.New("controller executable is empty")
	}
	if err := validateBundleLayout(layout); err != nil {
		return InstallBundle{}, err
	}
	return renderInstallBundle(value, layout, controllerBinary)
}

func validateBundleLayout(layout Layout) error {
	if err := validateBundleTargetPaths(layout); err != nil {
		return err
	}
	if err := validateBundleStatePaths(layout); err != nil {
		return err
	}
	return validateInstallDestinations(layout)
}

func validateBundleTargetPaths(layout Layout) error {
	for name, destination := range map[string]string{
		"configuration": layout.ConfigFile,
		"systemd unit":  layout.ServiceFile,
		"controller":    layout.BinaryFile,
		"state":         layout.StateDir,
		"credentials":   layout.CredentialDir,
	} {
		if !targetpath.IsAbs(destination) || strings.ContainsRune(destination, '\x00') || targetpath.Clean(destination) != destination {
			return fmt.Errorf("%s destination must be a clean absolute path", name)
		}
		if !systemdSafePath(destination) {
			return fmt.Errorf("%s destination contains unsupported characters", name)
		}
	}
	return nil
}

func validateBundleStatePaths(layout Layout) error {
	if layout.StateDatabaseFile == "" {
		return errors.New("planned controller state database path is required")
	}
	if !targetpath.IsAbs(layout.StateDatabaseFile) || targetpath.Clean(layout.StateDatabaseFile) != layout.StateDatabaseFile {
		return errors.New("state database destination must be a clean absolute path")
	}
	if !pathWithin(layout.StateDir, layout.StateDatabaseFile) || layout.StateDatabaseFile == layout.StateDir {
		return errors.New("state database must stay inside the private state directory")
	}
	if pathsOverlap(layout.StateDir, layout.CredentialDir) {
		return errors.New("state and credential directories must not overlap")
	}
	return nil
}

func validateInstallDestinations(layout Layout) error {
	files := []string{layout.ConfigFile, layout.ServiceFile, layout.BinaryFile}
	for _, filePath := range files {
		if pathWithin(layout.StateDir, filePath) || pathWithin(layout.CredentialDir, filePath) {
			return errors.New("installation files must stay outside state and credential directories")
		}
	}
	if layout.ConfigFile == layout.StateDatabaseFile || layout.ServiceFile == layout.BinaryFile {
		return errors.New("installation destinations overlap")
	}
	seen := make(map[string]struct{}, len(files))
	for _, filePath := range files {
		if _, exists := seen[filePath]; exists {
			return errors.New("installation file destinations must be unique")
		}
		seen[filePath] = struct{}{}
	}
	return nil
}

func renderInstallBundle(value config.Config, layout Layout, controllerBinary []byte) (InstallBundle, error) {

	value.Controller.StateStore.Path = layout.StateDatabaseFile
	// Adapter profiles loaded from adapters.d stay one file per adapter on the
	// installed host, so operators can still add or remove them by file.
	main := value
	main.Adapters = nil
	var adapterFiles []InstallFile
	adapterDir := targetpath.Join(targetpath.Dir(layout.ConfigFile), config.AdapterDirectoryName)
	for _, profile := range value.Adapters {
		if profile.Source == "" {
			main.Adapters = append(main.Adapters, profile)
			continue
		}
		content, err := yaml.Marshal(profile)
		if err != nil {
			return InstallBundle{}, errors.New("render validated adapter profile")
		}
		adapterFiles = append(adapterFiles, InstallFile{Path: targetpath.Join(adapterDir, profile.Source), Mode: 0o640, Owner: "root", Group: serviceAccount, Content: content})
	}
	configBytes, err := yaml.Marshal(main)
	if err != nil {
		return InstallBundle{}, errors.New("render validated controller configuration")
	}
	unit := renderServiceUnit(value, layout)
	bundle := InstallBundle{
		StateDir: layout.StateDir,
		Directories: []InstallDirectory{
			{Path: targetpath.Dir(layout.ConfigFile), Mode: 0o750, Owner: "root", Group: serviceAccount},
			{Path: layout.StateDir, Mode: 0o750, Owner: serviceAccount, Group: serviceAccount},
		},
		Files: append([]InstallFile{
			{Path: layout.BinaryFile, Mode: 0o755, Owner: "root", Group: "root", Content: append([]byte(nil), controllerBinary...)},
			{Path: layout.ConfigFile, Mode: 0o640, Owner: "root", Group: serviceAccount, Content: configBytes},
			{Path: layout.ServiceFile, Mode: 0o644, Owner: "root", Group: "root", Content: []byte(unit)},
		}, adapterFiles...),
	}
	if len(adapterFiles) > 0 {
		bundle.Directories = append(bundle.Directories, InstallDirectory{Path: adapterDir, Mode: 0o750, Owner: "root", Group: serviceAccount})
	}
	sort.Slice(bundle.Directories, func(i, j int) bool { return bundle.Directories[i].Path < bundle.Directories[j].Path })
	sort.Slice(bundle.Files, func(i, j int) bool { return bundle.Files[i].Path < bundle.Files[j].Path })
	return bundle, nil
}

func renderServiceUnit(value config.Config, layout Layout) string {
	var output strings.Builder
	output.WriteString("[Unit]\nDescription=Game Server Controller\nAfter=network-online.target\nWants=network-online.target\n\n")
	output.WriteString("[Service]\nType=simple\nUser=" + serviceAccount + "\nGroup=" + serviceAccount + "\n")
	output.WriteString("ExecStart=" + layout.BinaryFile + " serve --config " + layout.ConfigFile + "\n")
	output.WriteString("Restart=on-failure\nRestartSec=5s\nUMask=0077\n")
	if layout.StateDir == "/var/lib/gameserver-controller" {
		output.WriteString("StateDirectory=gameserver-controller\nStateDirectoryMode=0750\n")
	}
	output.WriteString("NoNewPrivileges=true\nPrivateTmp=true\nProtectSystem=strict\nProtectHome=true\n")
	output.WriteString("ProtectKernelTunables=true\nProtectKernelModules=true\nProtectControlGroups=true\n")
	output.WriteString("LockPersonality=true\nRestrictSUIDSGID=true\nReadWritePaths=" + layout.StateDir + "\n")
	for _, name := range ConfiguredCredentialNames(value) {
		output.WriteString("LoadCredentialEncrypted=" + name + ":" + targetpath.Join(layout.CredentialDir, name) + "\n")
	}
	output.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	return output.String()
}

// ApplyInstallBundle installs only absent files. Exact existing files are
// accepted for idempotency; differing files are preserved and cause failure.
// It reloads systemd but never enables or starts the service. If any host
// change fails, it undoes every change it made (see installJournal).
func ApplyInstallBundle(ctx context.Context, root string, host Host, bundle InstallBundle, operations InstallerHost) error {
	if err := checkInstallerInputs(ctx, host, root, bundle, operations); err != nil {
		return err
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return errors.New("resolve installation root")
	}
	if checkInstallationRootExists(root) != nil {
		return errors.New("installation root must be an existing real directory")
	}
	if err := preflightInstallBundle(root, bundle); err != nil {
		return err
	}
	journal := &installJournal{operations: operations}
	if err := journal.install(ctx, root, bundle); err != nil {
		return journal.rollback(ctx, err)
	}
	return nil
}

// install makes the host changes in order and records each one.
func (j *installJournal) install(ctx context.Context, root string, bundle InstallBundle) error {
	created, err := j.operations.EnsureServiceAccount(ctx, serviceAccount, mapRootPath(root, bundle.StateDir))
	j.accountCreated = created
	if err != nil {
		return errors.New("create or validate controller service account failed")
	}
	if err := j.installDirectories(ctx, root, bundle.Directories); err != nil {
		return err
	}
	if err := j.installFiles(ctx, root, bundle.Files); err != nil {
		return err
	}
	j.reloaded = true
	if err := j.operations.DaemonReload(ctx); err != nil {
		return errDaemonReload
	}
	return nil
}

func checkInstallerInputs(ctx context.Context, host Host, root string, bundle InstallBundle, operations InstallerHost) error {
	if checkNilContextAndOperations(ctx, operations) != nil {
		return errors.New("installer context and host operations are required")
	}
	if err := ctx.Err(); err != nil {
		return errors.New("installation was canceled")
	}
	if runtime.GOOS != "linux" || checkDebianSystemdHost(host) != nil {
		return errors.New("installation requires a supported Debian/systemd host")
	}
	if checkInstallationRootAbsolute(root) != nil {
		return errors.New("installation root must be absolute")
	}
	if err := checkInstallationBundleComplete(bundle); err != nil {
		return errors.New("installation bundle is incomplete or contains an invalid state directory")
	}
	return nil
}

func preflightInstallBundle(root string, bundle InstallBundle) error {
	for _, dir := range bundle.Directories {
		if unsafeInstallMode(dir.Mode) {
			return errors.New("installation directory permissions are unsafe")
		}
		path, err := mapInstallPath(root, dir.Path)
		if err != nil {
			return err
		}
		if !accountNamePattern.MatchString(dir.Owner) || !accountNamePattern.MatchString(dir.Group) {
			return errors.New("installation directory owner or group is invalid")
		}
		if err := checkInstallParents(root, filepath.Dir(path)); err != nil {
			return err
		}
		if err := preflightInstallDirectory(path, dir.Mode); err != nil {
			return err
		}
	}
	for _, file := range bundle.Files {
		if unsafeInstallMode(file.Mode) {
			return errors.New("installation file permissions are unsafe")
		}
		if !accountNamePattern.MatchString(file.Owner) || !accountNamePattern.MatchString(file.Group) {
			return errors.New("installation file owner or group is invalid")
		}
		path, err := mapInstallPath(root, file.Path)
		if err != nil {
			return err
		}
		if err := checkInstallParents(root, filepath.Dir(path)); err != nil {
			return err
		}
		if err := preflightInstallFile(path, file); err != nil {
			return err
		}
	}
	return nil
}

func (j *installJournal) installDirectories(ctx context.Context, root string, directories []InstallDirectory) error {
	for _, dir := range directories {
		// preflightInstallBundle already mapped every path without error.
		path, _ := mapInstallPath(root, dir.Path)
		if err := ensureInstallParents(root, filepath.Dir(path), j.createdDirectory); err != nil {
			return errors.New("prepare installation directory failed")
		}
		if err := j.installDirectory(ctx, path, dir); err != nil {
			return err
		}
	}
	return nil
}

func (j *installJournal) installDirectory(ctx context.Context, path string, dir InstallDirectory) error {
	created, err := ensureDirectory(path, dir.Mode)
	if created {
		j.createdDirectory(path)
	}
	if err != nil {
		return errors.New("prepare private installation directory failed")
	}
	if created {
		err = j.operations.Chown(ctx, path, dir.Owner, dir.Group)
	} else {
		err = j.chownExisting(ctx, path, dir.Owner, dir.Group)
	}
	if err != nil {
		return errors.New("set installation directory ownership failed")
	}
	return nil
}

func (j *installJournal) installFiles(ctx context.Context, root string, files []InstallFile) error {
	for _, file := range files {
		// preflightInstallBundle already mapped every path without error.
		path, _ := mapInstallPath(root, file.Path)
		if err := ensureInstallParents(root, filepath.Dir(path), j.createdDirectory); err != nil {
			return errors.New("prepare installation file directory failed")
		}
		if err := j.installFile(ctx, path, file); err != nil {
			return errors.New("install controller file failed")
		}
	}
	return nil
}

// checkNilContextAndOperations returns an error if context or operations are nil.
func checkNilContextAndOperations(ctx context.Context, operations InstallerHost) error {
	if ctx == nil || operations == nil {
		return errors.New("installer context and host operations are required")
	}
	return nil
}

// checkDebianSystemdHost returns an error if host is not a Debian systemd machine.
func checkDebianSystemdHost(host Host) error {
	if host.OSReleaseID != "debian" || !host.Systemd {
		return errors.New("installation requires a supported Debian/systemd host")
	}
	return nil
}

// checkInstallationRootAbsolute returns an error if root is not absolute.
func checkInstallationRootAbsolute(root string) error {
	if !filepath.IsAbs(root) {
		return errors.New("installation root must be absolute")
	}
	return nil
}

// checkInstallationBundleComplete returns an error if bundle.StateDir is invalid or empty.
func checkInstallationBundleComplete(bundle InstallBundle) error {
	if !filepath.IsAbs(bundle.StateDir) || filepath.Clean(bundle.StateDir) != bundle.StateDir || len(bundle.Files) == 0 || len(bundle.Directories) == 0 {
		return errors.New("installation bundle is incomplete or contains an invalid state directory")
	}
	return nil
}

// checkInstallationRootExists returns an error if root is not an existing real directory.
func checkInstallationRootExists(root string) error {
	rootInfo, err := os.Lstat(root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("installation root must be an existing real directory")
	}
	return nil
}

// unsafeInstallMode reports a group- or world-writable mode, or any setuid,
// setgid, or sticky bit. Go's FileMode carries those as fs.ModeSetuid,
// fs.ModeSetgid, and fs.ModeSticky, which os.Chmod applies; the raw Unix bits
// 0o7000 are rejected as well.
func unsafeInstallMode(mode fs.FileMode) bool {
	return mode.Perm()&0o022 != 0 || mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky|0o7000) != 0
}

func preflightInstallFile(path string, file InstallFile) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("installation target exists and is not a regular file")
	}
	content, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(content, file.Content) || info.Mode().Perm() != file.Mode.Perm() {
		return fmt.Errorf("installation target already exists with different content: %s", path)
	}
	return nil
}

// installFile keeps an identical existing file, re-asserting its ownership,
// or writes the file new and records it in the journal once it exists.
func (j *installJournal) installFile(ctx context.Context, path string, file InstallFile) error {
	if err := preflightInstallFile(path, file); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return j.chownExisting(ctx, path, file.Owner, file.Group)
	}
	temporaryPath, err := writeTemporaryInstallFile(ctx, path, file, j.operations)
	if temporaryPath != "" {
		// The temporary name is either linked into place or abandoned; a
		// removal failure leaves only an unused hidden file and cannot
		// change the outcome, so its error is not reported.
		defer os.Remove(temporaryPath)
	}
	if err != nil {
		return err
	}
	if err := os.Link(temporaryPath, path); err != nil {
		return err
	}
	j.createdFile(path)
	return syncDirectory(filepath.Dir(path))
}

// writeTemporaryInstallFile writes the content, mode and ownership to a
// temporary file next to path. It returns the temporary path whenever the
// file was created, so the caller can remove it.
func writeTemporaryInstallFile(ctx context.Context, path string, file InstallFile, operations InstallerHost) (string, error) {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".gsc-install-*")
	if err != nil {
		return "", err
	}
	if err := writeAndClose(temporary, file); err != nil {
		return temporary.Name(), err
	}
	return temporary.Name(), operations.Chown(ctx, temporary.Name(), file.Owner, file.Group)
}

// writeAndClose sets the mode, writes and syncs the content, and always
// closes the file. The first error wins; a Close error after an earlier
// failure adds nothing, because the caller removes the file either way.
func writeAndClose(temporary *os.File, file InstallFile) error {
	err := temporary.Chmod(file.Mode)
	if err == nil {
		_, err = temporary.Write(file.Content)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	return err
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	if closeErr := directory.Close(); syncErr == nil {
		syncErr = closeErr
	}
	return syncErr
}

// ensureDirectory creates a missing directory with mode, or accepts an
// existing one with exactly that mode. It reports whether it created the
// directory, also when setting the mode afterwards failed.
func ensureDirectory(path string, mode fs.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, mode); err != nil {
			return false, err
		}
		return true, os.Chmod(path, mode)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, errors.New("directory path is unavailable")
	}
	if info.Mode().Perm() != mode.Perm() {
		return false, errors.New("existing directory has unexpected permissions")
	}
	return false, nil
}

func preflightInstallDirectory(path string, mode fs.FileMode) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != mode.Perm() {
		return errors.New("installation directory exists with an unsafe type or mode")
	}
	return nil
}

// ensureInstallParents creates the missing directories between root and
// path, and passes each one it creates to created.
func ensureInstallParents(root, path string, created func(string)) error {
	parents, err := installParents(root, path)
	if err != nil {
		return err
	}
	for _, parent := range parents {
		exists, err := lstatInstallParent(parent)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if err := os.Mkdir(parent, 0o755); err != nil {
			return err
		}
		created(parent)
	}
	return nil
}

func checkInstallParents(root, path string) error {
	parents, err := installParents(root, path)
	if err != nil {
		return err
	}
	for _, parent := range parents {
		exists, err := lstatInstallParent(parent)
		if err != nil || !exists {
			return err
		}
	}
	return nil
}

// installParents lists the directories from below root down to path, which
// must stay inside root.
func installParents(root, path string) ([]string, error) {
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, errors.New("installation path escaped root")
	}
	var parents []string
	current := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		current = filepath.Join(current, part)
		parents = append(parents, current)
	}
	return parents, nil
}

// lstatInstallParent reports whether path exists, and refuses an existing
// path that is not a real directory.
func lstatInstallParent(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return true, errors.New("installation path contains a non-directory or symlink")
	}
	return true, nil
}

// systemdSafeRune reports whether r is an ASCII letter, a digit, or one of
// "_", ".", "/" and "-".
func systemdSafeRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("_./-", r)
}

func systemdSafePath(path string) bool {
	for _, character := range path {
		if !systemdSafeRune(character) {
			return false
		}
	}
	return true
}

func pathWithin(parent, candidate string) bool {
	return candidate == parent || strings.HasPrefix(candidate, strings.TrimSuffix(parent, "/")+"/")
}

func pathsOverlap(first, second string) bool {
	return pathWithin(first, second) || pathWithin(second, first)
}

func mapInstallPath(root, absolute string) (string, error) {
	if !filepath.IsAbs(absolute) || filepath.Clean(absolute) != absolute {
		return "", errors.New("installation artifact path must be clean and absolute")
	}
	return mapRootPath(root, absolute), nil
}

func mapRootPath(root, absolute string) string {
	return filepath.Join(root, strings.TrimPrefix(filepath.Clean(absolute), string(filepath.Separator)))
}
