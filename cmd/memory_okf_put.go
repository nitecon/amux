package main

import (
	"context"
	"io"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func memoryOKFPutCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.StringFlag{Name: "file", Value: "-", Usage: "OKF Markdown file or - for stdin"}, &cli.Int64Flag{Name: "expect-revision", Usage: "Expected semantic revision"}, &cli.BoolFlag{Name: "dry-run", Usage: "Validate and preview without writing"})
	return &cli.Command{Name: "put", Usage: "Create or replace a current memory document", ArgsUsage: "MEMORY_ID_OR_new", Flags: flags, Description: "Uses an explicit gateway scope; new IDs are assigned by the gateway. Relationship targets resolve only in that scope; unknown targets remain unresolved.", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := requiredOperand(cmd, "MEMORY_ID"); err != nil {
			return err
		}
		project, err := commandMemoryProject(ctx, cmd)
		if err != nil {
			return err
		}
		var reader io.Reader = cmd.Reader
		if path := cmd.String("file"); path != "-" {
			file, err := storage.OpenAsset(path)
			if err != nil {
				return err
			}
			defer file.Close()
			reader = file
		}
		gateway, err := configuredGateway()
		if err != nil {
			return err
		}
		var revision *int64
		if cmd.IsSet("expect-revision") {
			v := cmd.Int64("expect-revision")
			revision = &v
		}
		result, err := memory.PutOKF(ctx, gateway, project, cmd.Args().First(), revision, reader, cmd.Bool("dry-run"))
		if err != nil {
			return err
		}
		return writeMemoryJSON(cmd, result)
	}}
}
