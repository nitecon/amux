package main

import (
	"context"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memorySearchCommand() *cli.Command {
	return &cli.Command{
		Name: "search", Usage: "Rank current project memories, global guidance and authorized prior art using hybrid retrieval", ArgsUsage: "QUERY",
		Flags: append(memoryScopeFlags(),
			&cli.IntFlag{Name: "limit", Value: 10, Usage: "Maximum results (0 uses the default; maximum 100)"},
			&cli.StringFlag{Name: "concept-type", Usage: "Filter by concept type"},
			&cli.StringFlag{Name: "tag", Usage: "Filter by tag"},
			&cli.BoolFlag{Name: "rerank", Value: true, Usage: "Rerank results"},
		),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			request := memory.RetrievalRequest{Query: cmd.Args().First(), Limit: cmd.Int("limit"), ConceptType: cmd.String("concept-type"), Tag: cmd.String("tag")}
			if cmd.IsSet("rerank") {
				rerank := cmd.Bool("rerank")
				request.Rerank = &rerank
			}
			if err := memory.ValidateRetrievalRequest(request); err != nil {
				return err
			}
			project, err := commandMemoryProject(cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			result, err := gateway.RetrieveMemories(ctx, project, request)
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, result)
		},
	}
}

func memoryRebuildSearchCommand() *cli.Command {
	return &cli.Command{
		Name: "rebuild-search", Usage: "Rebuild the ranked memory corpus using models already installed on the gateway (global scope rebuilds global only)", Flags: memoryScopeFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			project, err := commandMemoryProject(cmd)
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
