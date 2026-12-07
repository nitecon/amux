package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/config"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsCommand() *cli.Command {
	return &cli.Command{
		Name:  "tools",
		Usage: "Read, inspect, and index checkout files",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "directory", Value: ".", Usage: "Checkout directory"},
		},
		Commands: append(append(codeGraphCommands(), textToolCommands()...), []*cli.Command{
			knowledgeCommand(),
			toolsSessionCommand(),
			toolsSpecsCommand(),
			toolsArtifactsCommand(),
			toolsReviewsCommand(),
			toolsCommsCommand(),
			toolsFindFilesCommand(),
			toolsOKFCommand(),
			toolsPatternsCommand(),
			toolsSyncCommand(),
			{
				Name: "summary", Usage: "Summarize current checkout files", ArgsUsage: "[PATH]",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() > 1 {
						return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
					}
					output, err := tools.Summary(ctx, cmd.String("directory"), cmd.Args().First())
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "cp", Usage: "Copy a file or merge a directory", ArgsUsage: "SOURCE DESTINATION",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 2); err != nil {
						return err
					}
					source, destination := cmd.Args().Get(0), cmd.Args().Get(1)
					if err := tools.Copy(ctx, cmd.String("directory"), source, destination); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Copied %s -> %s\n", source, destination)
					return err
				},
			},
			{
				Name: "mv", Usage: "Move a file or directory", ArgsUsage: "SOURCE DESTINATION",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 2); err != nil {
						return err
					}
					source, destination := cmd.Args().Get(0), cmd.Args().Get(1)
					if err := tools.Move(ctx, cmd.String("directory"), source, destination); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Moved %s -> %s\n", source, destination)
					return err
				},
			},
			{
				Name: "mkdir", Usage: "Create a directory and its parents", ArgsUsage: "PATH",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					path := cmd.Args().First()
					if err := tools.Mkdir(ctx, cmd.String("directory"), path); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Created %s\n", path)
					return err
				},
			},
			{
				Name: "rm", Usage: "Remove a file or directory", ArgsUsage: "PATH",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					path := cmd.Args().First()
					if err := tools.Remove(ctx, cmd.String("directory"), path); err != nil {
						return err
					}
					_, err := fmt.Fprintf(cmd.Writer, "Removed %s\n", path)
					return err
				},
			},
			{
				Name: "tree", Usage: "Show the checkout directory tree", ArgsUsage: "[PATH]",
				Flags: []cli.Flag{&cli.IntFlag{Name: "depth", Value: 3}, &cli.IntFlag{Name: "max-files", Value: 20}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() > 1 {
						return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
					}
					output, err := tools.Tree(ctx, cmd.String("directory"), cmd.Args().First(), cmd.Int("depth"), cmd.Int("max-files"))
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "list", Usage: "List checkout directory entries", ArgsUsage: "[PATH]",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "sizes"}, &cli.BoolFlag{Name: "all"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if cmd.Args().Len() > 1 {
						return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
					}
					output, err := tools.List(ctx, cmd.String("directory"), cmd.Args().First(), cmd.Bool("sizes"), cmd.Bool("all"))
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "search", Usage: "Search symbols, files or knowledge in this checkout", ArgsUsage: "QUERY",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project", Required: true}, &cli.StringFlag{Name: "type", Value: "symbol"}, &cli.StringFlag{Name: "file"}, &cli.StringFlag{Name: "kind"}, &cli.StringFlag{Name: "namespace"}, &cli.StringFlag{Name: "status"}, &cli.StringFlag{Name: "origin"}, &cli.StringFlag{Name: "language"}, &cli.StringFlag{Name: "relation"}, &cli.IntFlag{Name: "limit", Value: 20}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					gateway, err := configuredGateway()
					if err != nil {
						return err
					}
					optional := func(name string) *string {
						if !cmd.IsSet(name) {
							return nil
						}
						value := cmd.String(name)
						return &value
					}
					output, err := tools.Search(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), tools.SearchOptions{Type: cmd.String("type"), File: optional("file"), Kind: optional("kind"), Namespace: optional("namespace"), Status: optional("status"), Origin: optional("origin"), Language: optional("language"), Relation: optional("relation"), Limit: cmd.Int("limit")})
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "symbol", Usage: "Extract a symbol from a file or this checkout's gateway index", ArgsUsage: "NAME",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project"}, &cli.StringFlag{Name: "file"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					var output string
					var err error
					if cmd.String("file") != "" {
						output, err = tools.Symbol(ctx, cmd.String("directory"), cmd.Args().First(), cmd.String("file"))
					} else {
						if cmd.String("project") == "" {
							return fmt.Errorf("select a gateway project with --project for indexed symbol lookup")
						}
						gateway, connectionErr := configuredGateway()
						if connectionErr != nil {
							return connectionErr
						}
						output, err = tools.SymbolLookup(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First())
					}
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "index", Usage: "Index the selected checkout in its gateway project",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project", Required: true, Usage: "Gateway project identifier"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := noArguments(cmd); err != nil {
						return err
					}
					gateway, err := configuredGateway()
					if err != nil {
						return err
					}
					index, err := tools.Index(ctx, gateway, cmd.String("project"), cmd.String("directory"))
					if err != nil {
						return err
					}
					_, err = fmt.Fprintf(cmd.Writer, "Indexed %d files for %s (%s).\n", len(index.Files), index.ProjectIdent, index.ContentFingerprint)
					return err
				},
			},
			{
				Name: "symbols", Usage: "List symbols in a source file", ArgsUsage: "FILE",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					output, err := tools.Symbols(ctx, cmd.String("directory"), cmd.Args().First())
					if err != nil {
						return err
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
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
		}...),
	}
}

func configuredGateway() (*gatewayclient.Client, error) {
	path, err := config.DefaultClientPath()
	if err != nil {
		return nil, err
	}
	if err := config.LoadClient(path); err != nil {
		return nil, err
	}
	return gatewayclient.FromConfig()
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
