package main

import (
	"context"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryCopyCommand() *cli.Command {
	return &cli.Command{
		Name: "copy", Usage: "Copy a memory or a whole scope to another gateway scope", ArgsUsage: "[MEMORY_ID]",
		Description: "Creates fresh memory IDs. A single ID may be a unique prefix of at least 4 characters. Omit MEMORY_ID to copy all active records in the source scope. Supply the record revision for one ID or the source scope revision for bulk copy. A plain imported record edited since import is copied from its current content, type and tags; unverified old agent, source-file and condenser metadata is left unset. An uncertain outcome must be inspected before retrying.",
		Flags:       []cli.Flag{&cli.StringFlag{Name: "source-project", Usage: "Source gateway project ID or __global__ (defaults to the resolved project)"}, &cli.StringFlag{Name: "target-project", Usage: "Destination gateway project ID or __global__ (defaults to the resolved project)"}, &cli.Int64Flag{Name: "base-revision", Required: true}, &cli.BoolFlag{Name: "dry-run", Usage: "Validate and show source IDs without creating copies"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() > 1 {
				return exactArguments(cmd, 1)
			}
			source, target, err := commandMemoryEndpoints(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			req := memory.CopyRequest{TargetProject: target, BaseRevision: cmd.Int64("base-revision"), DryRun: cmd.Bool("dry-run")}
			if cmd.NArg() == 1 {
				req.GatewayMemoryID, err = memory.ResolveScopedCurrentID(ctx, gateway, source, cmd.Args().First())
				if err != nil {
					return err
				}
			}
			result, err := gateway.CopyMemory(ctx, source, req)
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, result)
		},
	}
}
