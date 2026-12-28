package main

import (
	"context"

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
			client, err := loadCommandGateway()
			if err != nil {
				return err
			}
			return client.ExportConversation(ctx, cmd.String("project"), cmd.String("id"), cmd.Writer)
		},
	}}}
}
