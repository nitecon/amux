package main

import (
	"context"

	"github.com/nitecon/amux/amuxruntime"
	"github.com/urfave/cli/v3"
)

func headlessCommand() *cli.Command {
	return &cli.Command{
		Name:    "headless",
		Aliases: []string{"c"},
		Usage:   "Run the client without the desktop",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "state", Usage: "Durable worker journal"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			// The configured client handles reloads and stops on cancellation.
			if err := noArguments(cmd); err != nil {
				return err
			}
			return amuxruntime.StartClient(ctx, cmd.String("state"), cmd.Writer, cmd.ErrWriter)
		},
	}
}
