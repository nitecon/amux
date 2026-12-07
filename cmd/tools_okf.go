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
	}, {
		Name: "import", Usage: "Preview or create authored knowledge files in the selected Git checkout", ArgsUsage: "PATH",
		Flags: []cli.Flag{&cli.StringFlag{Name: "project", Required: true, Usage: "Gateway repository project"}, &cli.BoolFlag{Name: "apply", Usage: "Create files after checking all paths"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "PATH"); err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			output, err := tools.ImportKnowledgeBundle(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), cmd.Bool("apply"))
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		},
	}, {
		Name: "export", Usage: "Export a bundle or current synthesized knowledge without overwriting files", ArgsUsage: "[PATH]",
		Flags: []cli.Flag{&cli.StringFlag{Name: "destination", Aliases: []string{"d"}, Required: true, Usage: "Checkout-relative destination"}, &cli.BoolFlag{Name: "with-index"}, &cli.StringFlag{Name: "project", Usage: "Gateway project for current synthesized knowledge"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() > 1 {
				return fmt.Errorf("expected at most one bundle path")
			}
			var gateway tools.IndexGateway
			if cmd.Args().Len() == 0 {
				if cmd.String("project") == "" {
					return fmt.Errorf("--project is required for synthesized export")
				}
				client, err := configuredGateway()
				if err != nil {
					return err
				}
				gateway = client
			}
			output, err := tools.ExportKnowledgeBundle(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), cmd.String("destination"), cmd.Bool("with-index"))
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, output)
			return err
		},
	}}}
}
