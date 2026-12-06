package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

func memoryRecordCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name: "projects", Usage: "List gateway memory projects as JSON",
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := noArguments(cmd); err != nil {
					return err
				}
				gateway, err := configuredGateway()
				if err != nil {
					return err
				}
				projects, err := gateway.MemoryProjects(ctx)
				if err != nil {
					return err
				}
				return writeMemoryJSON(cmd, projects)
			},
		},
		{
			Name: "list", Usage: "List current gateway memories as JSON",
			Flags: memoryScopeFlags(),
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
				records, err := memory.CurrentRecords(ctx, gateway, project)
				if err != nil {
					return err
				}
				return writeMemoryJSON(cmd, records)
			},
		},
		{
			Name: "get", Usage: "Fetch one current gateway memory by exact ID", ArgsUsage: "MEMORY_ID",
			Flags: memoryScopeFlags(),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := exactArguments(cmd, 1); err != nil {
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
				record, err := memory.CurrentRecord(ctx, gateway, project, cmd.Args().First())
				if err != nil {
					return err
				}
				return writeMemoryJSON(cmd, record)
			},
		},
		{
			Name: "store", Usage: "Store one current gateway memory as JSON", ArgsUsage: "CONTENT",
			Flags: append(memoryScopeFlags(), &cli.StringFlag{Name: "memory-type", Aliases: []string{"m"}, Usage: "Gateway memory type; global scope requires global, preference, or user_preference"}, &cli.StringFlag{Name: "tags", Aliases: []string{"t"}, Usage: "Comma-separated tags"}),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := exactArguments(cmd, 1); err != nil {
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
				var tags []string
				if cmd.String("tags") != "" {
					tags = strings.Split(cmd.String("tags"), ",")
				}
				result, err := memory.StoreCurrent(ctx, gateway, project, cmd.Args().First(), cmd.String("memory-type"), tags)
				if writeErr := writeMemoryMutationJSON(cmd, result); writeErr != nil {
					return writeErr
				}
				return err
			},
		},
		{
			Name: "update", Usage: "Update one current gateway memory with revision checking", ArgsUsage: "MEMORY_ID",
			Flags: append(memoryScopeFlags(), &cli.StringFlag{Name: "content", Required: true, Usage: "Replacement memory content"}, &cli.StringFlag{Name: "memory-type", Aliases: []string{"m"}, Usage: "Replacement gateway memory type"}, &cli.StringFlag{Name: "tags", Aliases: []string{"t"}, Usage: "Replacement comma-separated tags"}),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := exactArguments(cmd, 1); err != nil {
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
				content := cmd.String("content")
				var memoryType *string
				if cmd.IsSet("memory-type") {
					value := cmd.String("memory-type")
					memoryType = &value
				}
				var tags *[]string
				if cmd.IsSet("tags") {
					value := []string{}
					if cmd.String("tags") != "" {
						value = strings.Split(cmd.String("tags"), ",")
					}
					tags = &value
				}
				result, err := memory.UpdateCurrent(ctx, gateway, project, cmd.Args().First(), &content, memoryType, tags)
				if writeErr := writeMemoryMutationJSON(cmd, result); writeErr != nil {
					return writeErr
				}
				return err
			},
		},
		{
			Name: "forget", Usage: "Retain a revisioned tombstone for one gateway memory", ArgsUsage: "MEMORY_ID",
			Flags: memoryScopeFlags(),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := exactArguments(cmd, 1); err != nil {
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
				result, err := memory.ForgetCurrent(ctx, gateway, project, cmd.Args().First())
				if writeErr := writeMemoryMutationJSON(cmd, result); writeErr != nil {
					return writeErr
				}
				return err
			},
		},
	}
}

func memoryScopeFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "project", Usage: "Gateway project ID (required for project scope)"},
		&cli.StringFlag{Name: "scope", Value: string(memory.ProjectScope), Usage: "Memory scope: project or global"},
	}
}

func commandMemoryProject(cmd *cli.Command) (string, error) {
	return memory.RecordProject(cmd.String("project"), memory.RecordScope(cmd.String("scope")))
}

func writeMemoryJSON(cmd *cli.Command, value any) error {
	if value == nil {
		return fmt.Errorf("no memory result to encode")
	}
	return json.NewEncoder(cmd.Writer).Encode(value)
}

func writeMemoryMutationJSON(cmd *cli.Command, result memory.PushResult) error {
	if result.Action == "" {
		return nil
	}
	return writeMemoryJSON(cmd, result)
}
