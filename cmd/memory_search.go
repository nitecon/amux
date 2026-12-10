package main

import (
	"context"
	"io"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memorySearchCommand() *cli.Command {
	return &cli.Command{
		Name: "search", Usage: "Rank current project memories, global guidance and authorized prior art using hybrid retrieval", ArgsUsage: "QUERY",
		Flags: memoryRetrievalFlags(10),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			result, _, err := memoryRetrieve(ctx, cmd, 10)
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, result)
		},
	}
}

func memoryRetrievalFlags(defaultLimit int) []cli.Flag {
	return append(memoryScopeFlags(),
		&cli.IntFlag{Name: "limit", Value: defaultLimit, Usage: "Maximum results (0 uses the default; maximum 100)"},
		&cli.StringFlag{Name: "only", Usage: "Hard-filter results to one project already in the selected gateway corpus"},
		&cli.BoolFlag{Name: "no-project-boost", Usage: "Disable both current-project and global score boosts"},
		&cli.IntFlag{Name: "graph-depth", Usage: "Graph neighbor depth (default 1; 0 disables; maximum effective depth 2)"},
		&cli.StringFlag{Name: "concept-type", Usage: "Filter by concept type"},
		&cli.StringFlag{Name: "tag", Usage: "Filter by tag"},
		&cli.BoolFlag{Name: "rerank", Value: true, Usage: "Rerank results"},
	)
}

func memoryRetrieve(ctx context.Context, cmd *cli.Command, defaultLimit int) (*memory.RetrievalResponse, string, error) {
	if err := exactArguments(cmd, 1); err != nil {
		return nil, "", err
	}
	request := memory.RetrievalRequest{
		Query: cmd.Args().First(), Limit: cmd.Int("limit"), ConceptType: cmd.String("concept-type"), Tag: cmd.String("tag"),
		OnlyProject: cmd.String("only"), NoProjectBoost: cmd.Bool("no-project-boost"),
	}
	if request.Limit == 0 {
		request.Limit = defaultLimit
	}
	if cmd.IsSet("graph-depth") {
		depth := cmd.Int("graph-depth")
		request.GraphDepth = &depth
	}
	if cmd.IsSet("rerank") {
		value := cmd.Bool("rerank")
		request.Rerank = &value
	}
	if err := memory.ValidateRetrievalRequest(request); err != nil {
		return nil, "", err
	}
	project, err := commandMemoryProject(ctx, cmd)
	if err != nil {
		return nil, "", err
	}
	gateway, err := configuredGateway()
	if err != nil {
		return nil, "", err
	}
	result, err := gateway.RetrieveMemories(ctx, project, request)
	return result, project, err
}

func memoryContextCommand() *cli.Command {
	return &cli.Command{Name: "context", Usage: "Render bounded current memory context for a query", ArgsUsage: "QUERY", Flags: memoryRetrievalFlags(5), Action: func(ctx context.Context, cmd *cli.Command) error {
		response, project, err := memoryRetrieve(ctx, cmd, 5)
		if err != nil {
			return err
		}
		_, err = io.WriteString(cmd.Writer, memory.FormatRecall(project, response.Results))
		return err
	}}
}

func memoryRebuildSearchCommand() *cli.Command {
	return &cli.Command{
		Name: "rebuild-search", Usage: "Rebuild the ranked memory corpus using models already installed on the gateway (global scope rebuilds global only)", Flags: memoryScopeFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			project, err := commandMemoryProject(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			result, err := gateway.RebuildMemorySearch(ctx, project)
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, result)
		},
	}
}
