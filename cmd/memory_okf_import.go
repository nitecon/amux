package main

import (
	"bytes"
	"context"
	"errors"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func memoryOKFImportCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.StringFlag{Name: "root", Value: ".", Usage: "Existing root containing the input bundle"}, &cli.StringFlag{Name: "baselines", Usage: "Root-relative export receipt or gateway-ID revision map"}, &cli.BoolFlag{Name: "new-ids", Usage: "Create fresh records instead of updating existing gateway IDs"}, &cli.BoolFlag{Name: "apply", Usage: "Apply changes after preview validation"})
	return &cli.Command{Name: "import", Usage: "Preview or import current OKF documents", ArgsUsage: "SOURCE", Flags: flags, Description: "Preview is the default. Existing plain records require an export receipt or baseline map. New IDs create fresh records on every apply; relationship references are preserved unchanged and retries can duplicate records.", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := requiredOperand(cmd, "SOURCE"); err != nil {
			return err
		}
		project, err := commandMemoryProject(ctx, cmd)
		if err != nil {
			return err
		}
		root := cmd.String("root")
		var baselines map[string]int64
		if path := cmd.String("baselines"); path != "" {
			data, err := storage.ReadBoundedRegularFile(ctx, root, path, 4<<20)
			if err != nil {
				return err
			}
			baselines, err = memory.ReadOKFImportBaselines(ctx, bytes.NewReader(data), project)
			if err != nil {
				return err
			}
		}
		gateway, err := configuredGateway()
		if err != nil {
			return err
		}
		result, err := memory.ImportCurrentOKF(ctx, gateway, project, memory.OKFImportOptions{Root: root, Source: cmd.Args().First(), NewIDs: cmd.Bool("new-ids"), Apply: cmd.Bool("apply"), Baselines: baselines})
		if result != nil {
			if writeErr := writeMemoryJSON(cmd, result); writeErr != nil {
				return errors.Join(err, writeErr)
			}
		}
		return err
	}}
}
