package main

import (
	"fmt"

	"github.com/urfave/cli/v3"
)

func requiredOperand(cmd *cli.Command, label string) error {
	if cmd.NArg() == 1 {
		return nil
	}
	message := fmt.Sprintf("error: the following required arguments were not provided:\n  <%s>", label)
	if cmd.NArg() > 1 {
		message = fmt.Sprintf("error: unexpected argument '%s' found", cmd.Args().Get(1))
	}
	if _, err := fmt.Fprintf(cmd.ErrWriter, "%s\n\nUsage: %s <%s>\n\nFor more information, try '--help'.\n", message, cmd.FullName(), label); err != nil {
		return err
	}
	return cli.Exit("", 2)
}
