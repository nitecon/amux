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
		memoryRecallCommand(),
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
			Flags: memoryFilterFlags(0), Action: memoryFilteredRecords,
		},
		{
			Name: "get", Usage: "Fetch current gateway memories by ID or prefix", ArgsUsage: "MEMORY_ID [MEMORY_ID...]",
			Description: "Resolve 1–100 IDs or prefixes. Without --project or --scope the lookup covers every scope this caller may read. With either flag that scope is searched first and decides a prefix shared across scopes; an ID or prefix missing there is then looked up in the other readable scopes. One successful ID emits a record; batches emit ordered results with per-item errors.",
			Flags:       memoryScopeFlags(),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := memory.ValidateScopedLookupIDs(cmd.Args().Slice()); err != nil {
					return err
				}
				var results []memory.LookupResult
				if !cmd.IsSet("project") && !cmd.IsSet("scope") {
					gateway, err := configuredGateway()
					if err != nil {
						return err
					}
					results, err = memory.GetCurrentIDs(ctx, gateway, cmd.Args().Slice())
					if err != nil {
						return err
					}
					if len(results) == 1 && results[0].Memory == nil {
						return fmt.Errorf("%s: %s", results[0].Input, results[0].Error)
					}
					if len(results) == 1 {
						return writeMemoryJSON(cmd, results[0].Memory)
					}
					return writeMemoryJSON(cmd, results)
				}
				project, err := commandMemoryProject(ctx, cmd)
				if err != nil {
					return err
				}
				gateway, err := configuredGateway()
				if err != nil {
					return err
				}
				if cmd.Args().Len() == 1 && memory.ValidateRecordID(cmd.Args().First()) == nil {
					if record, err := gateway.GetMemory(ctx, project, cmd.Args().First()); err == nil {
						return writeMemoryJSON(cmd, record)
					}
				}
				results, err = memory.GetPreferredCurrentIDs(ctx, gateway, project, cmd.Args().Slice())
				if results == nil {
					return err
				}
				if err == nil && len(results) == 1 && results[0].Memory == nil {
					return fmt.Errorf("%s: %s", results[0].Input, results[0].Error)
				}
				var output any = results
				if len(results) == 1 && results[0].Memory != nil {
					output = results[0].Memory
				}
				if writeErr := writeMemoryJSON(cmd, output); writeErr != nil {
					return writeErr
				}
				return err
			},
		},
		{
			Name: "store", Usage: "Store one current gateway memory as JSON", ArgsUsage: "CONTENT",
			Description: "Creates a fresh structured memory; its complete OKF document, including metadata, is limited to 1 MiB.",
			Flags:       append(memoryScopeFlags(), &cli.StringFlag{Name: "memory-type", Aliases: []string{"m"}, Usage: "Memory type (default user)"}, &cli.StringFlag{Name: "tags", Aliases: []string{"t"}, Usage: "Comma-separated tags"}, &cli.StringFlag{Name: "agent", Aliases: []string{"a"}, Usage: "Descriptive source agent"}, &cli.StringFlag{Name: "source-file", Aliases: []string{"f"}, Usage: "Descriptive source file path"}),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := exactArguments(cmd, 1); err != nil {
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
				var tags []string
				if cmd.String("tags") != "" {
					tags = strings.Split(cmd.String("tags"), ",")
				}
				request := memory.StoreRequest{Content: cmd.Args().First(), MemoryType: cmd.String("memory-type"), Tags: tags}
				if cmd.IsSet("agent") {
					value := cmd.String("agent")
					request.Agent = &value
				}
				if cmd.IsSet("source-file") {
					value := cmd.String("source-file")
					request.SourceFile = &value
				}
				result, err := memory.StoreCurrent(ctx, gateway, project, request)
				if writeErr := writeMemoryMutationJSON(cmd, result); writeErr != nil {
					return writeErr
				}
				return err
			},
		},
		{
			Name: "update", Usage: "Update a memory by ID or unique prefix (at least 4 characters)", ArgsUsage: "MEMORY_ID",
			Description: "Give at least one of --content, --memory-type or --tags; omitted fields stay unchanged.",
			Flags:       append(memoryScopeFlags(), &cli.StringFlag{Name: "content", Usage: "Replacement memory content"}, &cli.StringFlag{Name: "memory-type", Aliases: []string{"m"}, Usage: "Replacement gateway memory type"}, &cli.StringFlag{Name: "tags", Aliases: []string{"t"}, Usage: "Replacement comma-separated tags"}),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := exactArguments(cmd, 1); err != nil {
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
				var content, memoryType *string
				if cmd.IsSet("content") {
					value := cmd.String("content")
					content = &value
				}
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
				id, err := memory.ResolveScopedCurrentID(ctx, gateway, project, cmd.Args().First())
				if err != nil {
					return err
				}
				result, err := memory.UpdateCurrent(ctx, gateway, project, id, content, memoryType, tags)
				if writeErr := writeMemoryMutationJSON(cmd, result); writeErr != nil {
					return writeErr
				}
				return err
			},
		},
		{
			Name: "forget", Usage: "Delete memories by ID or a reviewed query plan", ArgsUsage: "[MEMORY_ID]",
			Description: "An ID may be a unique prefix of at least 4 characters. Use --query to preview up to five matches. Save the JSON plan, then apply exactly those IDs and revisions with --plan-file FILE --apply; use - for stdin. No search or automatic retry occurs during apply.",
			Flags:       append(memoryScopeFlags(), &cli.StringFlag{Name: "query", Usage: "Preview matching memories"}, &cli.StringFlag{Name: "plan-file", Usage: "Reviewed JSON plan file, or - for stdin"}, &cli.BoolFlag{Name: "apply", Usage: "Apply the reviewed plan"}),
			Action: func(ctx context.Context, cmd *cli.Command) error {
				query, hasQuery := cmd.String("query"), cmd.IsSet("query")
				path, hasPlan := cmd.String("plan-file"), cmd.IsSet("plan-file")
				if hasQuery && (hasPlan || cmd.Bool("apply") || cmd.NArg() != 0) || hasPlan && (!cmd.Bool("apply") || cmd.NArg() != 0 || path == "") || !hasPlan && cmd.Bool("apply") {
					return fmt.Errorf("use --query alone to preview, or --plan-file FILE --apply to apply a reviewed plan")
				}
				if hasQuery && strings.TrimSpace(query) == "" {
					return fmt.Errorf("forget query must not be empty")
				}
				if !hasQuery && !hasPlan {
					if err := exactArguments(cmd, 1); err != nil {
						return err
					}
				}
				project, err := commandMemoryProject(ctx, cmd)
				if err != nil {
					return err
				}
				var plan *memory.ForgetQueryPlan
				if hasPlan {
					if path == "-" {
						plan, err = memory.ReadForgetQueryPlan(cmd.Reader)
					} else {
						plan, err = memory.ReadForgetQueryPlanFile(ctx, path)
					}
					if err != nil {
						return err
					}
					if plan.ProjectIdent != project {
						return fmt.Errorf("forget plan does not match selected scope")
					}
				}
				gateway, err := configuredGateway()
				if err != nil {
					return err
				}
				if hasQuery {
					plan, err := memory.PreviewForgetQuery(ctx, gateway, project, query)
					if err != nil {
						return err
					}
					return writeMemoryJSON(cmd, plan)
				}
				if hasPlan {
					result, err := memory.ApplyForgetQueryPlan(ctx, gateway, project, plan)
					if result != nil {
						if writeErr := writeMemoryJSON(cmd, result); writeErr != nil {
							return writeErr
						}
					}
					return err
				}
				id, err := memory.ResolveScopedCurrentID(ctx, gateway, project, cmd.Args().First())
				if err != nil {
					return err
				}
				result, err := memory.ForgetCurrent(ctx, gateway, project, id)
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
		&cli.StringFlag{Name: "project", Usage: "Gateway project ID (defaults to the bound worker or Amux-owned checkout)"},
		&cli.StringFlag{Name: "scope", Value: string(memory.ProjectScope), Usage: "Memory scope: project or global"},
	}
}

func commandMemoryProject(ctx context.Context, cmd *cli.Command) (string, error) {
	return memory.RecordProject(ctx, cmd.String("project"), memory.RecordScope(cmd.String("scope")))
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

// commandMemoryEndpoints selects the source and destination scopes of a move
// or copy. An omitted side is the resolved project.
func commandMemoryEndpoints(ctx context.Context, cmd *cli.Command) (source, target string, err error) {
	scopes := [2]string{cmd.String("source-project"), cmd.String("target-project")}
	for i, scope := range scopes {
		if strings.TrimSpace(scope) == memory.GlobalScopeIdent {
			scopes[i] = memory.GlobalScopeIdent
			continue
		}
		if scopes[i], err = memory.RecordProject(ctx, scope, memory.ProjectScope); err != nil {
			return "", "", err
		}
	}
	if scopes[0] == scopes[1] {
		return "", "", fmt.Errorf("source and target scopes must differ; set --source-project or --target-project")
	}
	return scopes[0], scopes[1], nil
}
