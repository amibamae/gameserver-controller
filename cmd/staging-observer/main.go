// Command staging-observer serves one read-only capability from a dedicated
// staging guest over the adapter stdio transport.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/amibamae/gameserver-controller/internal/adapterprocess"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const guestMachineIDPath = "/etc/machine-id"

type commandIO struct {
	input               io.Reader
	output, diagnostics io.Writer
}

func main() {
	streams := commandIO{input: os.Stdin, output: os.Stdout, diagnostics: os.Stderr}
	if err := run(context.Background(), os.Args[1:], streams, guestMachineIDPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, streams commandIO, machineIDPath string) error {
	flags := flag.NewFlagSet("staging-observer", flag.ContinueOnError)
	flags.SetOutput(streams.diagnostics)
	component := flags.String("component", "", "one observer: systemd or paper")
	path := flags.String("profile", "", "absolute path to the local staging observer JSON profile")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*path) {
		return errors.New("staging observer requires --profile with an absolute path and no positional arguments")
	}
	if *component != "systemd" && *component != "paper" {
		return errors.New("staging observer requires --component systemd or paper")
	}
	profile, err := loadProfile(*path)
	if err != nil {
		return err
	}
	if err := profile.verifyMachine(machineIDPath); err != nil {
		return err
	}
	return serve(ctx, profile, *component, streams)
}

func serve(ctx context.Context, profile observerProfile, component string, streams commandIO) error {
	schemas, err := schemaregistry.Load()
	if err != nil {
		return errors.New("could not load the observer protocol schemas")
	}
	implementation, err := profile.implementation(component, schemas.ProtocolVersion())
	if err != nil {
		return err
	}
	return adapterprocess.Serve(ctx, implementation, streams.input, streams.output, adapterprocess.ServeOptions{Schemas: schemas})
}
