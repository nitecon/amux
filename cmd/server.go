package main

import (
	"context"

	"github.com/nitecon/amux/config"
	"github.com/nitecon/amux/gateway"
	"github.com/urfave/cli/v3"
)

func serverCommand() *cli.Command {
	return &cli.Command{
		Name:    "server",
		Aliases: []string{"s"},
		Usage:   "Run the server",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "config", Aliases: []string{"c"}, Usage: "Load server YAML from FILE"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			if err := config.LoadServer(cmd.String("config")); err != nil {
				return err
			}
			return gateway.Start(ctx, version, cmd.Writer, cmd.ErrWriter)
		},
	}
}
