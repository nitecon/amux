package main

import (
	"context"

	"github.com/nitecon/amux/amuxruntime"
	"github.com/nitecon/amux/config"
	"github.com/urfave/cli/v3"
)

func conversationCommand() *cli.Command {
	return &cli.Command{Name: "conversation", Usage: "Read server conversations", Commands: []*cli.Command{{
		Name: "export", Usage: "Export the committed transcript as JSON Lines",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "project", Required: true},
			&cli.StringFlag{Name: "id", Required: true, Usage: "Task or agent UUID"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			path, err := config.DefaultClientPath()
			if err != nil {
				return err
			}
			if err := config.LoadClient(path); err != nil {
				return err
			}
			return amuxruntime.ExportConversation(ctx, cmd.String("project"), cmd.String("id"), cmd.Writer)
		},
	}}}
}
