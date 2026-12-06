package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsOKFCommand() *cli.Command {
	return &cli.Command{Name: "okf", Usage: "Inspect checkout OKF bundles", Commands: []*cli.Command{{
		Name: "validate", Usage: "Validate and summarize a bundle without changing the index", ArgsUsage: "PATH",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "PATH"); err != nil {
				return err
			}
			output, err := tools.ValidateKnowledgeBundle(ctx, cmd.String("directory"), cmd.Args().First())
			if err != nil {
				if _, writeErr := fmt.Fprintf(cmd.ErrWriter, "invalid OKF bundle: %v\n", err); writeErr != nil {
					return writeErr
				}
				return cli.Exit("", 2)
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		},
	}}}
}
