package main

import (
	"context"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func knowledgeCommand() *cli.Command {
	return &cli.Command{Name: "knowledge", Usage: "Read checkout-authored or explicitly imported knowledge", Description: "Without --import-directory, reads the selected checkout's .agents/knowledge via its gateway binding. With --import-directory, reads that completed Git-backed import only.", Flags: []cli.Flag{
		&cli.StringFlag{Name: "project", Required: true, Usage: "Destination gateway project identifier"},
		&cli.StringFlag{Name: "import-directory", Usage: "Relative checkout path of a completed knowledge import"},
	}, Commands: []*cli.Command{
		{Name: "get", Usage: "Show a compact knowledge card", ArgsUsage: "RESOURCE", Action: runKnowledgeCommand},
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
	project, directory, query := cmd.String("project"), cmd.String("directory"), cmd.Args().First()
	var output string
	var err error
	if importDir := cmd.String("import-directory"); importDir != "" {
		catalog, e := tools.LoadImportedKnowledge(ctx, directory, importDir, project)
		if e != nil {
			return e
		}
		if cmd.Name == "get" {
			output, err = catalog.Card(query)
		} else {
			output, err = catalog.Graph(ctx, query, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
		}
	} else {
		gateway, e := configuredGateway()
		if e != nil {
			return e
		}
		catalog, e := tools.LoadCheckoutAuthoredKnowledge(ctx, gateway, project, directory)
		if e != nil {
			return e
		}
		if cmd.Name == "get" {
			output, err = catalog.AuthoredKnowledgeCard(query)
		} else {
			output, err = catalog.GraphAuthored(ctx, query, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
		}
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}
