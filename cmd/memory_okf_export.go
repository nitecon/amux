package main

import (
	"context"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryOKFExportCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.StringFlag{Name: "root", Value: ".", Usage: "Existing root directory for the export"}, &cli.StringSliceFlag{Name: "id", Usage: "Export only the selected memory ID (repeatable)"}, &cli.BoolFlag{Name: "dry-run", Usage: "Validate and show files without writing"})
	return &cli.Command{Name: "export", Usage: "Export a current-only OKF bundle", ArgsUsage: "DIRECTORY", Flags: flags, Description: "Writes beneath an existing root without overwriting files. Plain memories receive a current export projection with no semantic revision. Structured documents retain their embedded source IDs; physical re-import reconciliation is not yet implemented.", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := requiredOperand(cmd, "DIRECTORY"); err != nil {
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
		result, err := memory.ExportCurrentOKF(ctx, gateway, project, cmd.String("root"), cmd.Args().First(), cmd.StringSlice("id"), cmd.Bool("dry-run"))
		if err != nil {
			return err
		}
		return writeMemoryJSON(cmd, result)
	}}
}
