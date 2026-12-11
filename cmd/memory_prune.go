package main

import (
	"context"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryPruneCommand() *cli.Command {
	return &cli.Command{Name: "prune", Usage: "Preview deletion of old memories with known low aggregate access", Flags: append(memoryScopeFlags(), &cli.Int64Flag{Name: "days", Value: 90}, &cli.Int64Flag{Name: "access-count", Value: 0}, &cli.BoolFlag{Name: "apply"}), Description: "Age uses the last gateway update, including import time. Unknown access baselines and superseded records are excluded. Preview is the default; --apply physically deletes eligible records and their search data.", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		project, err := commandMemoryProject(ctx, cmd)
		if err != nil {
			return err
		}
		gateway, err := configuredGateway()
		if err != nil {
			return err
		}
		result, err := gateway.PruneMemories(ctx, project, memory.PruneRequest{OlderThanDays: cmd.Int64("days"), MaxAccessCount: cmd.Int64("access-count"), Apply: cmd.Bool("apply")})
		if err != nil {
			return err
		}
		return writeMemoryJSON(cmd, result)
	}}
}
