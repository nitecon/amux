package main

import (
	"context"
	"strings"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryFilterFlags(limit int) []cli.Flag {
	return append(memoryScopeFlags(),
		&cli.StringFlag{Name: "memory-type", Aliases: []string{"m"}, Usage: "Match memory type exactly"},
		&cli.StringFlag{Name: "agent", Aliases: []string{"a"}, Usage: "Match the agent ID that last wrote the memory (or user), or its descriptive agent, exactly"},
		&cli.StringFlag{Name: "tags", Aliases: []string{"t"}, Usage: "Require all comma-separated tags"},
		&cli.IntFlag{Name: "limit", Aliases: []string{"k"}, Value: limit, Usage: "Maximum records; 0 means all"},
	)
}

func memoryFilteredRecords(ctx context.Context, cmd *cli.Command) error {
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
	filter := memory.CurrentFilter{MemoryType: cmd.String("memory-type"), Limit: cmd.Int("limit")}
	if cmd.IsSet("agent") {
		value := cmd.String("agent")
		filter.Agent = &value
	}
	if cmd.IsSet("tags") {
		filter.Tags = strings.Split(cmd.String("tags"), ",")
	}
	records, err := memory.FilterCurrentRecords(ctx, gateway, project, filter)
	if err != nil {
		return err
	}
	return writeMemoryJSON(cmd, records)
}

func memoryRecallCommand() *cli.Command {
	return &cli.Command{
		Name: "recall", Usage: "Filter current memories in one gateway scope as JSON",
		Description: "Reads current records without incrementing access counts. Results are ordered by update time, then ID.",
		Flags:       memoryFilterFlags(10), Action: memoryFilteredRecords,
	}
}
