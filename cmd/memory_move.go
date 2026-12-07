package main

import (
	"context"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryMoveCommand() *cli.Command {
	return &cli.Command{
		Name: "move", Usage: "Move one memory ID between gateway scopes", ArgsUsage: "MEMORY_ID",
		Description: "Moves a stable gateway memory ID or unique prefix of at least 4 characters. Source and target are explicit gateway project IDs; use __global__ for global scope. The source revision is required for conflict checking. Prefixes resolve in the source scope; use the full ID from the receipt for a retry after a move.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "source-project", Required: true, Usage: "Current gateway project ID or __global__"},
			&cli.StringFlag{Name: "target-project", Required: true, Usage: "Destination gateway project ID or __global__"},
			&cli.Int64Flag{Name: "base-revision", Required: true, Usage: "Current source gateway revision"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			id, err := memory.ResolveScopedCurrentID(ctx, gateway, cmd.String("source-project"), cmd.Args().First())
			if err != nil {
				return err
			}
			result, err := memory.MoveCurrentRecord(ctx, gateway, cmd.String("source-project"), id, cmd.String("target-project"), cmd.Int64("base-revision"))
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, result)
		},
	}
}
