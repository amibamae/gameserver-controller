package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

func runStagingAttach(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("controller staging-attach", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "", "dedicated staging controller configuration")
	serverID := flags.String("server", "", "defined staging server ID")
	confirmation := flags.String("confirm", "", "confirmation printed by the local preview")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *configPath == "" || *serverID == "" {
		return errors.New("staging-attach requires --config PATH and --server ID and accepts no positional arguments")
	}
	value, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	result, err := controllerruntime.RunStagingAttachment(ctx, value, controllerruntime.StagingAttachmentRequest{
		ConfigPath: *configPath, ServerID: *serverID, Confirmation: *confirmation,
	}, controllerruntime.Options{
		ControllerVersion: buildIdentity, CredentialDirectory: os.Getenv("CREDENTIALS_DIRECTORY"),
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}
