package main

import (
	"context"
	"errors"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryEnrichCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.BoolFlag{Name: "apply", Usage: "Apply the proposed enrichment"})
	return &cli.Command{Name: "enrich", Usage: "Fill missing structural memory descriptors", ArgsUsage: "[MEMORY_ID ...]", Flags: flags,
		Description: "Preview is the default. Omit IDs to inspect the selected scope. Records without a verified current snapshot are reported as skipped.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			project, err := commandMemoryProject(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			result, err := memory.EnrichCurrent(ctx, gateway, project, cmd.Args().Slice(), cmd.Bool("apply"))
			if result != nil {
				if writeErr := writeMemoryJSON(cmd, result); writeErr != nil {
					return errors.Join(err, writeErr)
				}
			}
			return err
		},
	}
}
