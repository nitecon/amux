package main

import (
	"context"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func knowledgeCommand() *cli.Command {
	return &cli.Command{Name: "knowledge", Usage: "Read knowledge from the selected checkout", Description: "Without --import-directory, reads the composed checkout. With --import-directory, reads that completed Git-backed import only.", Flags: []cli.Flag{
		&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout; a local snapshot elsewhere)"},
		&cli.StringFlag{Name: "import-directory", Usage: "Relative checkout path of a completed knowledge import"},
	}, Commands: []*cli.Command{
		{Name: "get", Usage: "Show a compact knowledge card", ArgsUsage: "RESOURCE", Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "Emit the full resource, its direct edges and access count as JSON"}}, Action: runKnowledgeCommand},
		{Name: "graph", Usage: "Traverse links within the selected knowledge source", ArgsUsage: "RESOURCE", Flags: []cli.Flag{
			&cli.StringFlag{Name: "relation", Aliases: []string{"r"}},
			&cli.StringFlag{Name: "direction", Aliases: []string{"d"}, Value: "both", Usage: "Direction: in, out, or both"},
			&cli.IntFlag{Name: "depth", Aliases: []string{"D"}, Value: 1},
			&cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 20},
		}, Action: runKnowledgeCommand},
	}}
}

func runKnowledgeCommand(ctx context.Context, cmd *cli.Command) error {
	if err := exactArguments(cmd, 1); err != nil {
		return err
	}
	directory, query := cmd.String("directory"), cmd.Args().First()
	if err := validateOptionalToolsProject(cmd); err != nil {
		return err
	}
	project, err := tools.OptionalProject(ctx, cmd.String("project"))
	if err != nil {
		return err
	}
	var output string
	if importDir := cmd.String("import-directory"); importDir != "" {
		var catalog *tools.ImportedKnowledge
		var e error
		if project != "" {
			catalog, e = tools.LoadImportedKnowledge(ctx, directory, importDir, project)
		} else {
			catalog, e = tools.LoadLocalImportedKnowledge(ctx, directory, importDir)
		}
		if e != nil {
			return e
		}
		if cmd.Name == "get" && cmd.Bool("json") {
			output, err = catalog.CardJSON(ctx, query)
		} else if cmd.Name == "get" {
			output, err = catalog.Card(ctx, query)
		} else {
			output, err = catalog.Graph(ctx, query, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
		}
	} else {
		// The interface stays genuinely nil for a local snapshot.
		var gateway tools.IndexGateway
		if project != "" {
			client, e := configuredGateway()
			if e != nil {
				return e
			}
			gateway = client
		}
		catalog, e := tools.LoadKnowledgeSnapshot(ctx, gateway, project, directory, nil)
		if e != nil {
			return e
		}
		if cmd.Name == "get" && cmd.Bool("json") {
			output, err = catalog.CardJSON(ctx, query)
		} else if cmd.Name == "get" {
			output, err = catalog.Card(ctx, query)
		} else {
			output, err = catalog.Graph(ctx, query, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
		}
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}
