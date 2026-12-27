package main

import (
	"context"
	"fmt"
	"os"

	"github.com/nitecon/amux/update"
	"github.com/urfave/cli/v3"
)

func uninstallCommand() *cli.Command {
	return &cli.Command{
		Name:  "uninstall",
		Usage: "Remove the installed Amux release; settings and data are kept",
		Action: func(_ context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			executable, err := os.Executable()
			if err != nil {
				return err
			}
			if err := update.Uninstall(executable); err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.Writer, "amux was uninstalled.")
			return err
		},
	}
}
