package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsCommand() *cli.Command {
	return &cli.Command{
		Name:  "tools",
		Usage: "Read checkout files and Markdown",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "directory", Value: ".", Usage: "Checkout directory"},
		},
		Commands: []*cli.Command{
			{
				Name:      "read",
				Usage:     "Read a file, optionally limited to a line range",
				ArgsUsage: "FILE",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "lines", Usage: "Line or range: N, START:END, START:, :END"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					output, err := tools.Read(ctx, cmd.String("directory"), cmd.Args().First(), cmd.String("lines"))
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name:  "doc",
				Usage: "Read Markdown outlines and sections",
				Commands: []*cli.Command{
					{
						Name:      "outline",
						Usage:     "Show a Markdown heading outline",
						ArgsUsage: "FILE",
						Action: func(ctx context.Context, cmd *cli.Command) error {
							if err := exactArguments(cmd, 1); err != nil {
								return err
							}
							output, err := tools.Outline(ctx, cmd.String("directory"), cmd.Args().First())
							if err != nil {
								return err
							}
							_, err = io.WriteString(cmd.Writer, output)
							return err
						},
					},
					{
						Name:      "section",
						Usage:     "Return a Markdown section by heading",
						ArgsUsage: "FILE HEADING",
						Action: func(ctx context.Context, cmd *cli.Command) error {
							if err := exactArguments(cmd, 2); err != nil {
								return err
							}
							output, err := tools.Section(ctx, cmd.String("directory"), cmd.Args().Get(0), cmd.Args().Get(1))
							if err != nil {
								return err
							}
							_, err = io.WriteString(cmd.Writer, output)
							return err
						},
					},
				},
			},
		},
	}
}

func exactArguments(cmd *cli.Command, count int) error {
	if cmd.Args().Len() < count {
		return fmt.Errorf("missing required argument")
	}
	if cmd.Args().Len() > count {
		return fmt.Errorf("unexpected argument %q", cmd.Args().Get(count))
	}
	return nil
}
