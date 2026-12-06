package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

// codeGraphCommands are thin CLI adapters over checkout-backed code graphs.
func codeGraphCommands() []*cli.Command {
	project := func() cli.Flag {
		return &cli.StringFlag{Name: "project", Required: true, Usage: "Gateway project identifier"}
	}
	limit := func() cli.Flag {
		return &cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 20, Usage: "Maximum edges to return"}
	}
	const resource = "RESOURCE_URI"
	const description = "Accepts a canonical repo:// or symbol:// code URI. Knowledge resources and name lookup are not yet supported."
	return []*cli.Command{
		{Name: "graph", Usage: "Traverse checkout code relationships", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), &cli.StringFlag{Name: "relation", Aliases: []string{"r"}, Usage: "Relationship type"}, &cli.StringFlag{Name: "direction", Aliases: []string{"d"}, Value: "both", Usage: "Direction: in, out, or both"}, &cli.IntFlag{Name: "depth", Aliases: []string{"D"}, Value: 1, Usage: "Maximum traversal depth"}, limit()}, Action: runCodeGraphCommand},
		{Name: "refs", Usage: "Show incoming and outgoing code calls", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), limit(), &cli.BoolFlag{Name: "all", Usage: "Include unresolved references"}}, Action: runCodeGraphCommand},
		{Name: "imports", Usage: "Show incoming and outgoing code imports", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), limit()}, Action: runCodeGraphCommand},
		{Name: "impls", Usage: "Show code inheritance and implementation relationships", Description: description, ArgsUsage: resource,
			Flags: []cli.Flag{project(), limit()}, Action: runCodeGraphCommand},
	}
}

func runCodeGraphCommand(ctx context.Context, cmd *cli.Command) error {
	if err := exactArguments(cmd, 1); err != nil {
		return err
	}
	gateway, err := configuredGateway()
	if err != nil {
		return err
	}
	project, directory, resource := cmd.String("project"), cmd.String("directory"), cmd.Args().First()
	var output string
	switch cmd.Name {
	case "graph":
		output, err = tools.Graph(ctx, gateway, project, directory, resource, tools.GraphOptions{Relation: cmd.String("relation"), Direction: cmd.String("direction"), Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
	case "refs":
		output, err = tools.Refs(ctx, gateway, project, directory, resource, cmd.Int("limit"), cmd.Bool("all"))
	case "imports":
		output, err = tools.Imports(ctx, gateway, project, directory, resource, cmd.Int("limit"))
	case "impls":
		output, err = tools.Implementations(ctx, gateway, project, directory, resource, cmd.Int("limit"))
	default:
		return fmt.Errorf("unknown code graph command %q", cmd.Name)
	}
	if err != nil {
		return err
	}
	_, err = io.WriteString(cmd.Writer, output)
	return err
}
