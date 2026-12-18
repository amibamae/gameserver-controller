// Command config-check validates a local controller configuration without
// resolving secrets or contacting external systems.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func validCommand(args []string) bool {
	switch len(args) {
	case 2:
		return args[0] == "validate"
	case 4:
		return args[0] == "rehearsal-release"
	case 6:
		return args[0] == "rehearsal"
	}
	return false
}

func run(args []string, stdout, stderr io.Writer) error {
	if !validCommand(args) {
		fmt.Fprintln(stderr, "usage: config-check validate <config.yaml>")
		fmt.Fprintln(stderr, "       config-check rehearsal <config.yaml> <backup-result.json> <backup-id> <generation-id> <result-sha256>")
		fmt.Fprintln(stderr, "       config-check rehearsal-release <config.yaml> <artifact-id> <local-file>")
		return fmt.Errorf("invalid command")
	}
	value, err := config.Load(args[1])
	if err != nil {
		return err
	}
	if err := controllerruntime.Validate(value); err != nil {
		return err
	}
	switch args[0] {
	case "rehearsal-release":
		if err := checkRehearsalRelease(value, args[1], args[2], args[3]); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "local artifact matches the signed rehearsal release")
		return nil
	case "rehearsal":
		if err := checkRehearsal(value, args[2], args[3], args[4], args[5]); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "offline rehearsal inputs match (one staging server, one VM maximum, pinned backup result)")
		return nil
	}
	fmt.Fprintf(stdout, "configuration valid (schema v%d, %d adapter profiles, %d environments, %d servers)\n",
		value.SchemaVersion, len(value.Adapters), len(value.Environments), len(value.Servers))
	return nil
}
