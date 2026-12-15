package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/urfave/cli/v3"
)

func memoryCommand() *cli.Command {
	return &cli.Command{
		Name:  "memory",
		Usage: "Manage current gateway memories and local inference models",
		Commands: append(memoryRecordCommands(), memoryMoveCommand(), memoryCopyCommand(), memoryPruneCommand(), memoryEnrichCommand(), memorySearchCommand(), memoryContextCommand(), memoryRebuildSearchCommand(), memoryOKFCommand(), &cli.Command{
			Name:  "models",
			Usage: "Install and check local inference models",
			Commands: []*cli.Command{
				{
					Name:  "install",
					Usage: "Download and verify pinned memory inference assets",
					Action: func(ctx context.Context, cmd *cli.Command) error {
						if err := noArguments(cmd); err != nil {
							return err
						}
						return memory.InstallInferenceAssets(ctx, cmd.Writer)
					},
				},
				{
					Name:  "check",
					Usage: "Verify and exercise installed memory inference models",
					Action: func(ctx context.Context, cmd *cli.Command) error {
						if err := noArguments(cmd); err != nil {
							return err
						}
						if err := memory.CheckInference(ctx); err != nil {
							return err
						}
						_, err := fmt.Fprintln(cmd.Writer, "Memory inference models are ready.")
						return err
					},
				},
			},
		}),
	}
}

func memoryCopyCommand() *cli.Command {
	return &cli.Command{
		Name: "copy", Usage: "Copy a memory or a whole scope to another gateway scope", ArgsUsage: "[MEMORY_ID]",
		Description: "Creates fresh memory IDs. A single ID may be a unique prefix of at least 4 characters. Omit MEMORY_ID to copy all active records in the source scope. Supply the record revision for one ID or the source scope revision for bulk copy. A plain imported record edited since import is copied from its current content, type and tags; unverified old agent, source-file and condenser metadata is left unset. An uncertain outcome must be inspected before retrying.",
		Flags:       []cli.Flag{&cli.StringFlag{Name: "source-project", Usage: "Source gateway project ID or __global__ (defaults to the resolved project)"}, &cli.StringFlag{Name: "target-project", Usage: "Destination gateway project ID or __global__ (defaults to the resolved project)"}, &cli.Int64Flag{Name: "base-revision", Required: true}, &cli.BoolFlag{Name: "dry-run", Usage: "Validate and show source IDs without creating copies"}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.NArg() > 1 {
				return exactArguments(cmd, 1)
			}
			source, target, err := commandMemoryEndpoints(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			req := memory.CopyRequest{TargetProject: target, BaseRevision: cmd.Int64("base-revision"), DryRun: cmd.Bool("dry-run")}
			if cmd.NArg() == 1 {
				req.GatewayMemoryID, err = memory.ResolveScopedCurrentID(ctx, gateway, source, cmd.Args().First())
				if err != nil {
					return err
				}
			}
			result, err := gateway.CopyMemory(ctx, source, req)
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, result)
		},
	}
}

func memoryEnrichCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.BoolFlag{Name: "apply", Usage: "Apply the proposed enrichment"})
	return &cli.Command{Name: "enrich", Usage: "Fill missing structural memory descriptors", ArgsUsage: "[MEMORY_ID ...]", Flags: flags,
		Description: "Preview is the default. Omit IDs to inspect the selected scope. Records without a verified current snapshot are reported as skipped.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			project, err := commandMemoryProject(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			result, err := memory.EnrichCurrent(ctx, gateway, project, cmd.Args().Slice(), cmd.Bool("apply"))
			if result != nil {
				if writeErr := writeMemoryJSON(cmd, result); writeErr != nil {
					return errors.Join(err, writeErr)
				}
			}
			return err
		},
	}
}

func memoryMoveCommand() *cli.Command {
	return &cli.Command{
		Name: "move", Usage: "Move one memory or preview a whole-scope move", ArgsUsage: "[MEMORY_ID]",
		Description: "Moves one ID or unique prefix of at least 4 characters. Use --all with no ID to preview a whole-scope move, and --all --apply to move it. The base revision fences the record or source scope. Prefixes resolve in the source scope; use the full ID from the receipt for a retry after a move.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "source-project", Usage: "Current gateway project ID or __global__ (defaults to the resolved project)"},
			&cli.StringFlag{Name: "target-project", Usage: "Destination gateway project ID or __global__ (defaults to the resolved project)"},
			&cli.Int64Flag{Name: "base-revision", Required: true, Usage: "Current source gateway revision"},
			&cli.BoolFlag{Name: "all", Usage: "Select the complete source scope (preview by default)"},
			&cli.BoolFlag{Name: "apply", Usage: "Apply a whole-scope move"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Bool("all") {
				if cmd.NArg() != 0 {
					return fmt.Errorf("--all cannot be combined with an ID")
				}
			} else {
				if cmd.Bool("apply") {
					return fmt.Errorf("--apply requires --all")
				}
				if err := exactArguments(cmd, 1); err != nil {
					return err
				}
			}
			source, target, err := commandMemoryEndpoints(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			if cmd.Bool("all") {
				result, err := gateway.MoveMemoryScope(ctx, source, memory.MoveScopeRequest{TargetProject: target, BaseRevision: cmd.Int64("base-revision"), Apply: cmd.Bool("apply")})
				if err != nil {
					return err
				}
				return writeMemoryJSON(cmd, result)
			}
			id, err := memory.ResolveScopedCurrentID(ctx, gateway, source, cmd.Args().First())
			if err != nil {
				return err
			}
			result, err := memory.MoveCurrentRecord(ctx, gateway, source, id, target, cmd.Int64("base-revision"))
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, result)
		},
	}
}

func memoryOKFCommand() *cli.Command {
	commands := []*cli.Command{{
		Name: "get", Usage: "Read the stored gateway OKF document snapshot", ArgsUsage: "MEMORY_ID",
		Flags: memoryScopeFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "MEMORY_ID"); err != nil {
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
			bundle, err := memory.LoadOKFCurrentBundle(ctx, gateway, project)
			if err != nil {
				return err
			}
			document, err := bundle.Document(cmd.Args().First())
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, document)
			return err
		},
	}, {
		Name: "validate", Usage: "Validate an OKF Markdown document", ArgsUsage: "FILE",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "FILE"); err != nil {
				return err
			}
			var reader io.Reader = cmd.Reader
			if cmd.Args().First() != "-" {
				file, err := storage.OpenAsset(cmd.Args().First())
				if err != nil {
					return memoryOKFError(cmd, err, false)
				}
				defer file.Close()
				reader = file
			}
			count, err := memory.ValidateOKF(ctx, reader)
			if err != nil {
				var inputErr *memory.OKFInputError
				return memoryOKFError(cmd, err, !errors.As(err, &inputErr))
			}
			_, err = fmt.Fprintf(cmd.Writer, "<result status=\"okf_valid\" diagnostics=\"%d\"/>\n", count)
			return err
		},
	}}
	commands = append(commands, memoryOKFPutCommand(), memoryOKFExportCommand(), memoryOKFImportCommand())
	return &cli.Command{Name: "okf", Usage: "Manage current memory OKF documents", Commands: append(commands, memoryOKFReadCommands()...)}
}

func memoryOKFError(cmd *cli.Command, err error, validation bool) error {
	if validation {
		if _, writeErr := fmt.Fprintln(cmd.ErrWriter, "Error: Configuration error: "+err.Error()); writeErr != nil {
			return writeErr
		}
		return cli.Exit("", 1)
	}
	var assetErr *storage.AssetTypeError
	if errors.As(err, &assetErr) && assetErr.Mode.IsDir() {
		if runtime.GOOS == "windows" {
			err = syscall.Errno(5)
		} else {
			err = syscall.EISDIR
		}
	}
	message := err.Error()
	var errno syscall.Errno
	if errors.As(err, &errno) {
		message = errno.Error()
		if first, size := utf8.DecodeRuneInString(message); size > 0 {
			message = string(unicode.ToUpper(first)) + message[size:]
		}
		message = fmt.Sprintf("%s (os error %d)", message, errno)
	}
	if _, writeErr := fmt.Fprintf(cmd.ErrWriter, "Error: IO error: %s\n\nCaused by:\n    %s\n", message, message); writeErr != nil {
		return writeErr
	}
	return cli.Exit("", 1)
}

func memoryOKFExportCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.StringFlag{Name: "root", Value: ".", Usage: "Existing root directory for the export"}, &cli.StringSliceFlag{Name: "id", Usage: "Export only the selected memory ID (repeatable)"}, &cli.BoolFlag{Name: "dry-run", Usage: "Validate and show files without writing"})
	return &cli.Command{Name: "export", Usage: "Export a current-only OKF bundle", ArgsUsage: "DIRECTORY", Flags: flags, Description: "Writes beneath an existing root without overwriting files. Plain memories receive a current export projection with no semantic revision. Structured documents retain their embedded source IDs; physical re-import reconciliation is not yet implemented.", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := requiredOperand(cmd, "DIRECTORY"); err != nil {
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
		result, err := memory.ExportCurrentOKF(ctx, gateway, project, cmd.String("root"), cmd.Args().First(), cmd.StringSlice("id"), cmd.Bool("dry-run"))
		if err != nil {
			return err
		}
		return writeMemoryJSON(cmd, result)
	}}
}

func memoryOKFImportCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.StringFlag{Name: "root", Value: ".", Usage: "Existing root containing the input bundle"}, &cli.StringFlag{Name: "baselines", Usage: "Root-relative export receipt or gateway-ID revision map"}, &cli.BoolFlag{Name: "new-ids", Usage: "Create fresh records instead of updating existing gateway IDs"}, &cli.BoolFlag{Name: "apply", Usage: "Apply changes after preview validation"})
	return &cli.Command{Name: "import", Usage: "Preview or import current OKF documents", ArgsUsage: "SOURCE", Flags: flags, Description: "Preview is the default. Existing plain records require an export receipt or baseline map. New IDs create fresh records on every apply; relationship references are preserved unchanged and retries can duplicate records.", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := requiredOperand(cmd, "SOURCE"); err != nil {
			return err
		}
		project, err := commandMemoryProject(ctx, cmd)
		if err != nil {
			return err
		}
		root := cmd.String("root")
		var baselines map[string]int64
		if path := cmd.String("baselines"); path != "" {
			data, err := storage.ReadBoundedRegularFile(ctx, root, path, 4<<20)
			if err != nil {
				return err
			}
			baselines, err = memory.ReadOKFImportBaselines(ctx, bytes.NewReader(data), project)
			if err != nil {
				return err
			}
		}
		gateway, err := configuredGateway()
		if err != nil {
			return err
		}
		result, err := memory.ImportCurrentOKF(ctx, gateway, project, memory.OKFImportOptions{Root: root, Source: cmd.Args().First(), NewIDs: cmd.Bool("new-ids"), Apply: cmd.Bool("apply"), Baselines: baselines})
		if result != nil {
			if writeErr := writeMemoryJSON(cmd, result); writeErr != nil {
				return errors.Join(err, writeErr)
			}
		}
		return err
	}}
}

func memoryOKFPutCommand() *cli.Command {
	flags := append(memoryScopeFlags(), &cli.StringFlag{Name: "file", Value: "-", Usage: "OKF Markdown file or - for stdin"}, &cli.Int64Flag{Name: "expect-revision", Usage: "Expected semantic revision"}, &cli.BoolFlag{Name: "dry-run", Usage: "Validate and preview without writing"})
	return &cli.Command{Name: "put", Usage: "Create or replace a current memory document", ArgsUsage: "MEMORY_ID_OR_new", Flags: flags, Description: "Uses an explicit gateway scope; new IDs are assigned by the gateway. Relationship targets resolve only in that scope; unknown targets remain unresolved.", Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := requiredOperand(cmd, "MEMORY_ID"); err != nil {
			return err
		}
		project, err := commandMemoryProject(ctx, cmd)
		if err != nil {
			return err
		}
		var reader io.Reader = cmd.Reader
		if path := cmd.String("file"); path != "-" {
			file, err := storage.OpenAsset(path)
			if err != nil {
				return err
			}
			defer file.Close()
			reader = file
		}
		gateway, err := configuredGateway()
		if err != nil {
			return err
		}
		var revision *int64
		if cmd.IsSet("expect-revision") {
			v := cmd.Int64("expect-revision")
			revision = &v
		}
		result, err := memory.PutOKF(ctx, gateway, project, cmd.Args().First(), revision, reader, cmd.Bool("dry-run"))
		if err != nil {
			return err
		}
		return writeMemoryJSON(cmd, result)
	}}
}

func memoryOKFReadCommands() []*cli.Command {
	bundle := func(ctx context.Context, cmd *cli.Command) (*memory.OKFCurrentBundle, error) {
		project, err := memory.ParseOKFBundle(cmd.Args().First())
		if err != nil {
			return nil, err
		}
		gateway, err := configuredGateway()
		if err != nil {
			return nil, err
		}
		return memory.LoadOKFCurrentBundle(ctx, gateway, project)
	}
	return []*cli.Command{
		{Name: "read", Usage: "Read a current memory bundle document", ArgsUsage: "BUNDLE PATH", Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 2 {
				return fmt.Errorf("expected BUNDLE and PATH")
			}
			b, err := bundle(ctx, cmd)
			if err != nil {
				return err
			}
			value, err := b.Read(ctx, cmd.Args().Get(1))
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, value)
			return err
		}},
		{Name: "list", Usage: "List a current memory bundle directory", ArgsUsage: "BUNDLE [PATH]", Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() < 1 || cmd.Args().Len() > 2 {
				return fmt.Errorf("expected BUNDLE and optional PATH")
			}
			b, err := bundle(ctx, cmd)
			if err != nil {
				return err
			}
			path := "/"
			if cmd.Args().Len() == 2 {
				path = cmd.Args().Get(1)
			}
			entries, err := b.List(ctx, path)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, memory.MarshalOKFBundleEntries(entries))
			return err
		}},
		{Name: "index", Usage: "Render a current memory bundle index", ArgsUsage: "BUNDLE", Flags: []cli.Flag{&cli.StringFlag{Name: "type"}, &cli.StringFlag{Name: "tag"}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "BUNDLE"); err != nil {
				return err
			}
			if cmd.IsSet("type") && cmd.IsSet("tag") {
				return fmt.Errorf("type and tag cannot be combined")
			}
			b, err := bundle(ctx, cmd)
			if err != nil {
				return err
			}
			var typ, tag *string
			if cmd.IsSet("type") {
				v := cmd.String("type")
				typ = &v
			}
			if cmd.IsSet("tag") {
				v := cmd.String("tag")
				tag = &v
			}
			value, err := b.Index(ctx, typ, tag)
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, value)
			return err
		}},
		{Name: "graph", Usage: "Traverse current scoped memory relationships", ArgsUsage: "MEMORY_ID", Flags: append(memoryScopeFlags(), &cli.StringFlag{Name: "direction", Value: "out"}, &cli.StringFlag{Name: "relation"}, &cli.IntFlag{Name: "depth", Value: 2}, &cli.IntFlag{Name: "limit", Aliases: []string{"k"}, Value: 100}), Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := requiredOperand(cmd, "MEMORY_ID"); err != nil {
				return err
			}
			direction := map[string]string{"out": "outgoing", "in": "incoming", "both": "both"}[cmd.String("direction")]
			if direction == "" {
				return fmt.Errorf("invalid graph direction %q", cmd.String("direction"))
			}
			project, err := commandMemoryProject(ctx, cmd)
			if err != nil {
				return err
			}
			gateway, err := configuredGateway()
			if err != nil {
				return err
			}
			b, err := memory.LoadOKFCurrentBundle(ctx, gateway, project)
			if err != nil {
				return err
			}
			var relation *string
			if cmd.IsSet("relation") {
				value := cmd.String("relation")
				relation = &value
			}
			value, err := b.Graph(ctx, cmd.Args().First(), memory.OKFGraphOptions{Direction: direction, Relation: relation, Depth: cmd.Int("depth"), Limit: cmd.Int("limit")})
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.Writer, value)
			return err
		}},
	}
}

func memoryPruneCommand() *cli.Command {
	return &cli.Command{Name: "prune", Usage: "Preview deletion of old memories with known low aggregate access", Flags: append(memoryScopeFlags(), &cli.Int64Flag{Name: "days", Value: 90}, &cli.Int64Flag{Name: "access-count", Value: 0}, &cli.BoolFlag{Name: "apply"}), Description: "Age uses the last gateway update, including import time. Unknown access baselines and superseded records are excluded. Preview is the default; --apply physically deletes eligible records and their search data.", Action: func(ctx context.Context, cmd *cli.Command) error {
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
		result, err := gateway.PruneMemories(ctx, project, memory.PruneRequest{OlderThanDays: cmd.Int64("days"), MaxAccessCount: cmd.Int64("access-count"), Apply: cmd.Bool("apply")})
		if err != nil {
			return err
		}
		return writeMemoryJSON(cmd, result)
	}}
}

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
