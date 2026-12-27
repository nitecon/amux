package main

import (
	"context"
	"os"

	"github.com/nitecon/amux/client"
	"github.com/urfave/cli/v3"
)

func headlessCommand() *cli.Command {
	return &cli.Command{
		Name:    "headless",
		Aliases: []string{"c"},
		Usage:   "Run the client without the desktop",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "state", Usage: "Durable worker journal"},
			&cli.BoolFlag{Name: "desktop", Hidden: true},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			// The configured client handles reloads and stops on cancellation.
			if err := noArguments(cmd); err != nil {
				return err
			}
			return client.Start(ctx, cmd.String("state"), cmd.Bool("desktop"), os.Args[1:], cmd.Writer, cmd.ErrWriter)
		},
	}
}
