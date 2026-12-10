package main

import (
	"context"
	"fmt"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryCommand() *cli.Command {
	return &cli.Command{
		Name:  "memory",
		Usage: "Manage current gateway memories and local inference models",
		Commands: append(memoryRecordCommands(), memoryMoveCommand(), memoryCopyCommand(), memoryPruneCommand(), memoryEnrichCommand(), memorySearchCommand(), memoryContextCommand(), memoryRebuildSearchCommand(), memoryOKFCommand(), &cli.Command{
			Name:  "models",
			Usage: "Install and check local inference models",
			Commands: []*cli.Command{
				{
					Name:  "install",
					Usage: "Download and verify pinned memory inference assets",
					Action: func(ctx context.Context, cmd *cli.Command) error {
						if err := noArguments(cmd); err != nil {
							return err
						}
						return memory.InstallInferenceAssets(ctx, cmd.Writer)
					},
				},
				{
					Name:  "check",
					Usage: "Verify and exercise installed memory inference models",
					Action: func(ctx context.Context, cmd *cli.Command) error {
						if err := noArguments(cmd); err != nil {
							return err
						}
						if err := memory.CheckInference(ctx); err != nil {
							return err
						}
						_, err := fmt.Fprintln(cmd.Writer, "Memory inference models are ready.")
						return err
					},
				},
			},
		}),
	}
}
