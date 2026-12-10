package main

import (
	"context"
	"fmt"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryMoveCommand() *cli.Command {
	return &cli.Command{
		Name: "move", Usage: "Move one memory or preview a whole-scope move", ArgsUsage: "[MEMORY_ID]",
		Description: "Moves one ID or unique prefix of at least 4 characters. Use --all with no ID to preview a whole-scope move, and --all --apply to move it. The base revision fences the record or source scope. Prefixes resolve in the source scope; use the full ID from the receipt for a retry after a move.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "source-project", Required: true, Usage: "Current gateway project ID or __global__"},
			&cli.StringFlag{Name: "target-project", Required: true, Usage: "Destination gateway project ID or __global__"},
			&cli.Int64Flag{Name: "base-revision", Required: true, Usage: "Current source gateway revision"},
			&cli.BoolFlag{Name: "all", Usage: "Select the complete source scope (preview by default)"},
			&cli.BoolFlag{Name: "apply", Usage: "Apply a whole-scope move"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Bool("all") {
				if cmd.NArg() != 0 {
					return fmt.Errorf("--all cannot be combined with an ID")
				}
			} else {
				if cmd.Bool("apply") {
					return fmt.Errorf("--apply requires --all")
				}
				if err := exactArguments(cmd, 1); err != nil {
					return err
				}
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			if cmd.Bool("all") {
				result, err := gateway.MoveMemoryScope(ctx, cmd.String("source-project"), memory.MoveScopeRequest{TargetProject: cmd.String("target-project"), BaseRevision: cmd.Int64("base-revision"), Apply: cmd.Bool("apply")})
				if err != nil {
					return err
				}
				return writeMemoryJSON(cmd, result)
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
