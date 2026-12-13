package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/amibamae/gameserver-controller/internal/credential"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
	"github.com/amibamae/gameserver-controller/internal/wasabistorage"
)

const maxBackupReceiptBytes = 8 << 10

type wasabiBackupCommand struct {
	action   string
	bucket   string
	region   string
	endpoint string
	input    string
	output   string
}

func runWasabiBackup(ctx context.Context, args []string, stderr io.Writer) error {
	command, err := parseWasabiBackup(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	return command.run(ctx)
}

func parseWasabiBackup(args []string, stderr io.Writer) (wasabiBackupCommand, error) {
	var cmd wasabiBackupCommand
	if len(args) == 0 || (args[0] != "promote" && args[0] != "restore") {
		return cmd, errors.New("wasabi-backup requires promote or restore")
	}
	cmd.action = args[0]
	flags := flag.NewFlagSet("controller wasabi-backup "+cmd.action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cmd.bucket, "bucket", "", "dedicated versioned Wasabi bucket")
	flags.StringVar(&cmd.region, "region", "", "Wasabi region")
	flags.StringVar(&cmd.endpoint, "endpoint", "", "HTTPS Wasabi endpoint for the region")
	flags.StringVar(&cmd.input, "input", "", "local upload description or protected receipt")
	flags.StringVar(&cmd.output, "output", "", "new local protected receipt or verified archive")
	if err := flags.Parse(args[1:]); err != nil {
		return cmd, err
	}
	if flags.NArg() != 0 || slices.Contains([]string{cmd.bucket, cmd.region, cmd.endpoint, cmd.input, cmd.output}, "") {
		return cmd, errors.New("wasabi-backup requires --bucket, --region, --endpoint, --input and --output; positional arguments are not accepted")
	}
	return cmd, nil
}

func (c wasabiBackupCommand) run(ctx context.Context) error {
	impl, err := c.storage()
	if err != nil {
		return err
	}
	if c.action == "promote" {
		upload, err := readBackupDescription[wasabistorage.BackupUpload](c.input)
		if err != nil {
			return err
		}
		return writeNewBackupFile(c.output, func(out *os.File) error {
			receipt, err := c.promote(ctx, impl, upload)
			if err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(receipt)
		})
	}
	receipt, err := readBackupDescription[wasabistorage.ProtectedBackupReceipt](c.input)
	if err != nil {
		return err
	}
	return writeNewBackupFile(c.output, func(out *os.File) error {
		return impl.RestoreProtectedBackup(ctx, receipt, out)
	})
}

type wasabiBackupIntentFile struct {
	Region   string                              `json:"region"`
	Endpoint string                              `json:"endpoint"`
	Intent   wasabistorage.ProtectedBackupIntent `json:"intent"`
}

func (c wasabiBackupCommand) promote(ctx context.Context, impl *wasabistorage.Adapter, upload wasabistorage.BackupUpload) (wasabistorage.ProtectedBackupReceipt, error) {
	path := c.output + ".pending"
	pending, err := readBackupDescription[wasabiBackupIntentFile](path)
	if err == nil {
		if pending.Region != c.region || pending.Endpoint != c.endpoint || pending.Intent.Upload != upload {
			return wasabistorage.ProtectedBackupReceipt{}, errors.New("existing backup intent does not match the selected upload and Wasabi endpoint")
		}
		return impl.ReconcileProtectedBackup(ctx, pending.Intent)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return wasabistorage.ProtectedBackupReceipt{}, err
	}
	return impl.PromoteBackup(ctx, upload, func(intent wasabistorage.ProtectedBackupIntent) error {
		return writeBackupIntent(path, wasabiBackupIntentFile{Region: c.region, Endpoint: c.endpoint, Intent: intent})
	})
}

func writeBackupIntent(path string, intent wasabiBackupIntentFile) error {
	if err := writeNewBackupFile(path, func(out *os.File) error {
		return json.NewEncoder(out).Encode(intent)
	}); err != nil {
		return err
	}
	// The directory entry must survive a controller crash before CopyObject
	// is allowed. Filesystems without directory sync fail before dispatch.
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	if err := errors.Join(directory.Sync(), directory.Close()); err != nil {
		return errors.Join(errors.New("could not durably publish the Wasabi backup copy intent"), err)
	}
	return nil
}

func (c wasabiBackupCommand) storage() (*wasabistorage.Adapter, error) {
	role := "recovery"
	if c.action == "promote" {
		role = "promotion"
	}
	reference := "systemd-credential://gsc-wasabi-" + role
	settings := wasabistorage.Config{
		AdapterID: "storage.wasabi-recovery", StorageProfileID: "isolated-backup", EnvironmentID: "isolated-recovery",
		Container: c.bucket, KeyPrefix: "backups/", Region: c.region, EndpointURL: c.endpoint,
		AccessKeyIDRef: reference + "-access-key-id", SecretAccessKeyRef: reference + "-secret-access-key",
		MaxObjectBytes: 5 * 1024 * 1024 * 1024, RequireVersionIDs: true,
	}
	if err := wasabistorage.ValidateConfig(settings); err != nil {
		return nil, err
	}
	resolver, err := credential.FromEnvironment()
	if err != nil {
		return nil, err
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		return nil, err
	}
	return wasabistorage.New(settings, schemas.ProtocolVersion(), resolver)
}

func readBackupDescription[T any](path string) (T, error) {
	var value T
	file, err := os.Open(path)
	if err != nil {
		return value, err
	}
	// A read-only descriptor has no buffered output to flush.
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBackupReceiptBytes {
		return value, errors.New("backup description must be a regular file of at most 8192 bytes")
	}
	decoder := json.NewDecoder(io.LimitReader(file, maxBackupReceiptBytes+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return value, errors.New("invalid backup description JSON")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return value, errors.New("backup description must contain exactly one JSON value")
	}
	return value, nil
}

// writeNewBackupFile publishes a private temporary file only after verification
// and refuses to replace a prior archive or receipt, including concurrent output.
func writeNewBackupFile(destination string, write func(*os.File) error) error {
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		return errors.New("backup output must be a new file")
	}
	file, err := os.CreateTemp(filepath.Dir(destination), ".gsc-backup-*")
	if err != nil {
		return err
	}
	// Best effort removal of an unpublished temporary file cannot make
	// an existing receipt or archive unsafe.
	defer os.Remove(file.Name())
	if err := write(file); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Link(file.Name(), destination)
}
