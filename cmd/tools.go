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
		// Legacy callers group short flags, such as `grep -il`.
		UseShortOptionHandling: true,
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
				Flags: []cli.Flag{&cli.IntFlag{Name: "depth", Aliases: []string{"d"}, Value: 3}, &cli.IntFlag{Name: "max-files", Aliases: []string{"m"}, Value: 20}},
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
				Flags: []cli.Flag{&cli.BoolFlag{Name: "sizes", Aliases: []string{"s"}}, &cli.BoolFlag{Name: "all", Aliases: []string{"a"}}},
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
				Flags: []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project; omitted uses a fresh local snapshot"}, &cli.StringFlag{Name: "type", Aliases: []string{"t"}, Value: "symbol"}, &cli.StringFlag{Name: "file", Aliases: []string{"f"}}, &cli.StringFlag{Name: "kind"}, &cli.StringFlag{Name: "namespace"}, &cli.StringFlag{Name: "status"}, &cli.StringFlag{Name: "origin"}, &cli.StringFlag{Name: "language"}, &cli.StringFlag{Name: "relation"}, &cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 20}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					gateway, err := optionalToolsGateway(cmd)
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
				Name: "symbol", Usage: "Extract a symbol from a file or this checkout", ArgsUsage: "NAME",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project"}, &cli.StringFlag{Name: "file", Aliases: []string{"f"}}, &cli.StringFlag{Name: "type", Aliases: []string{"t"}, Usage: "Keep only this symbol kind, such as fn, method, struct or type"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					var output string
					var err error
					if err := validateOptionalToolsProject(cmd); err != nil {
						return err
					}
					if cmd.String("file") != "" {
						output, err = tools.Symbol(ctx, cmd.String("directory"), cmd.Args().First(), cmd.String("file"), cmd.String("type"))
					} else {
						gateway, connectionErr := optionalToolsGateway(cmd)
						if connectionErr != nil {
							return connectionErr
						}
						output, err = tools.SymbolLookup(ctx, gateway, cmd.String("project"), cmd.String("directory"), cmd.Args().First(), cmd.String("type"))
					}
					if err != nil {
						return err
					}
					if cmd.String("file") != "" {
						if gateway, e := optionalToolsGateway(cmd); e == nil {
							tools.ObserveKnowledgePaths(ctx, gateway, cmd.String("project"), cmd.String("directory"), []string{cmd.String("file")})
						}
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name: "index", Usage: "Index the selected checkout locally or in its gateway project",
				Flags: []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project; omitted uses a temporary local snapshot"}, &cli.BoolFlag{Name: "rebuild", Hidden: true, Usage: "Accepted for legacy callers; every index is already a fresh snapshot"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := noArguments(cmd); err != nil {
						return err
					}
					gateway, err := optionalToolsGateway(cmd)
					if err != nil {
						return err
					}
					if gateway == nil {
						output, err := tools.RefreshIndex(ctx, nil, "", cmd.String("directory"), nil, false)
						if err != nil {
							return err
						}
						_, err = io.WriteString(cmd.Writer, output)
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
				Flags: []cli.Flag{&cli.StringFlag{Name: "project"}, &cli.StringFlag{Name: "type", Aliases: []string{"t"}, Usage: "Keep only this symbol kind, such as fn, method, struct or type"}},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					if err := validateOptionalToolsProject(cmd); err != nil {
						return err
					}
					output, err := tools.Symbols(ctx, cmd.String("directory"), cmd.Args().First(), cmd.String("type"))
					if err != nil {
						return err
					}
					if gateway, e := optionalToolsGateway(cmd); e == nil {
						tools.ObserveKnowledgePaths(ctx, gateway, cmd.String("project"), cmd.String("directory"), []string{cmd.Args().First()})
					}
					_, err = io.WriteString(cmd.Writer, output)
					return err
				},
			},
			{
				Name:      "read",
				Usage:     "Read a file or gateway-bound knowledge document",
				ArgsUsage: "FILE_OR_RESOURCE",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "lines", Usage: "Line or range: N, START:END, START:, :END"},
					&cli.StringFlag{Name: "project", Usage: "Gateway project for virtual resources; omitted uses local checkout"},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
					return toolsDocument(ctx, cmd, "read", cmd.Args().First(), cmd.String("lines"))
				},
			},
			{
				Name:  "doc",
				Usage: "Read Markdown outlines and sections",
				Commands: []*cli.Command{
					{
						Name:      "outline",
						Usage:     "Show a Markdown heading outline",
						ArgsUsage: "FILE_OR_RESOURCE",
						Flags:     []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project for virtual resources; omitted uses local checkout"}},
						Action: func(ctx context.Context, cmd *cli.Command) error {
							if err := exactArguments(cmd, 1); err != nil {
								return err
							}
							return toolsDocument(ctx, cmd, "outline", cmd.Args().First(), "")
						},
					},
					{
						Name:      "section",
						Usage:     "Return a Markdown section by heading",
						ArgsUsage: "FILE_OR_RESOURCE HEADING",
						Flags:     []cli.Flag{&cli.StringFlag{Name: "project", Usage: "Gateway project for virtual resources; omitted uses local checkout"}},
						Action: func(ctx context.Context, cmd *cli.Command) error {
							if err := exactArguments(cmd, 2); err != nil {
								return err
							}
							return toolsDocument(ctx, cmd, "section", cmd.Args().Get(0), cmd.Args().Get(1))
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
	client, err := gatewayclient.FromConfig()
	if err != nil {
		return nil, err
	}
	// Every gateway command carries the caller: the bound worker when there
	// is one, otherwise the human caller of this enrolled device.
	return client.WithCaller(tools.BoundCaller()), nil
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
