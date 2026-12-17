package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/nitecon/amux/worker/conversation"
	"github.com/urfave/cli/v3"
)

func migrateCommand() *cli.Command {
	return &cli.Command{Name: "migrate", Usage: "Migrate data from earlier Amux releases", Commands: []*cli.Command{
		exportMigrationCommand("memory", "Import a verified agent-memory v13 SQLite export", migrateMemory),
		exportMigrationCommand("tools", "Import a verified agent-knowledge schema-v2 SQLite export", migrateKnowledge), {
			Name:  "conversations",
			Usage: "Convert v0.11 transcripts on a quiesced gateway (dry run unless --apply)",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "database", Required: true, Usage: "Gateway SQLite file with the Release B schema initialized"},
				&cli.StringFlag{Name: "standalone-map", Usage: "JSON object keyed by legacy standalone conversation UUID"},
				&cli.StringFlag{Name: "author-map", Usage: "JSON object keyed by project and legacy session UUID, containing durable agent UUIDs"},
				&cli.StringSliceFlag{Name: "worker-journal", Usage: "Quiesced Release A worker database to check for pending delivery (repeat per device)"},
				&cli.StringSliceFlag{Name: "archive-root", Usage: "Collected device transcript directory (repeat for each root)"},
				&cli.BoolFlag{Name: "apply", Usage: "Commit verified history and delete superseded source records and collected files"},
			},
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := noArguments(cmd); err != nil {
					return err
				}
				return conversation.Migrate(ctx, conversation.MigrateOptions{
					Database:       cmd.String("database"),
					StandaloneMap:  cmd.String("standalone-map"),
					AuthorMap:      cmd.String("author-map"),
					WorkerJournals: cmd.StringSlice("worker-journal"),
					ArchiveRoots:   cmd.StringSlice("archive-root"),
					Apply:          cmd.Bool("apply"),
				}, cmd.Writer)
			},
		}}}
}

// exportMigrationCommand imports a standalone SQLite export: a preview unless
// --apply, which first saves the export to --backup for rollback.
func exportMigrationCommand(name, usage string, action cli.ActionFunc) *cli.Command {
	return &cli.Command{
		Name:  name,
		Usage: usage,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "source", Required: true, Usage: "Standalone SQLite export"},
			&cli.StringFlag{Name: "mapping", Required: true, Usage: "Explicit JSON scope and record mappings"},
			&cli.StringFlag{Name: "backup", Usage: "Protected rollback SQLite backup path (required with --apply)"},
			&cli.BoolFlag{Name: "apply", Usage: "Apply the reviewed migration plan; otherwise preview only"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			return action(ctx, cmd)
		},
	}
}

func migrateMemory(ctx context.Context, cmd *cli.Command) error {
	var options memory.LegacyImportOptions
	if err := readMigrationMapping(cmd.String("mapping"), &options); err != nil {
		return err
	}
	source, err := memory.ReadLegacyMemory(ctx, cmd.String("source"))
	if err != nil {
		return err
	}
	batches, err := memory.PlanLegacyMemory(source, options)
	if err != nil {
		return err
	}
	if !cmd.Bool("apply") {
		return json.NewEncoder(cmd.Writer).Encode(struct {
			Plan         memory.LegacyImportPreview `json:"plan"`
			CleanupReady bool                       `json:"cleanup_ready"`
		}{memory.PreviewLegacyMemory(source, batches), false})
	}
	if cmd.String("backup") == "" {
		return fmt.Errorf("--apply requires --backup to retain the original export for rollback")
	}
	gateway, err := configuredGateway()
	if err != nil {
		return err
	}
	if err := storage.SaveSQLiteExport(ctx, cmd.String("source"), cmd.String("backup"), source.SHA256); err != nil {
		return err
	}
	result, applyErr := memory.ApplyLegacyMemory(ctx, gateway, batches)
	if err := json.NewEncoder(cmd.Writer).Encode(struct {
		SourceSHA256 string                          `json:"source_sha256"`
		Backup       string                          `json:"backup"`
		Current      *memory.LegacyImportApplyResult `json:"current"`
		CleanupReady bool                            `json:"cleanup_ready"`
	}{source.SHA256, cmd.String("backup"), result, false}); err != nil {
		return err
	}
	return applyErr
}

func readMigrationMapping(path string, options any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (2<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 2<<20 {
		return fmt.Errorf("migration mapping exceeds 2 MiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(options); err != nil {
		return fmt.Errorf("read explicit migration mappings: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("mapping must contain one JSON object")
	}
	return nil
}

func migrateKnowledge(ctx context.Context, cmd *cli.Command) error {
	return runKnowledgeMigration(ctx, cmd, tools.ImportKnowledgeWithAccess)
}

func runKnowledgeMigration(ctx context.Context, cmd *cli.Command, importKnowledge func(context.Context, tools.KnowledgeImportGateway, tools.KnowledgeSource, tools.KnowledgeGitImport) (tools.KnowledgeImportReceipt, error)) error {
	var options tools.KnowledgeGitImport
	if err := readMigrationMapping(cmd.String("mapping"), &options); err != nil {
		return err
	}
	source, err := tools.ReadKnowledgeSource(ctx, cmd.String("source"))
	if err != nil {
		return err
	}
	preview, err := tools.PreviewKnowledgeGit(source, options)
	if err != nil {
		return err
	}
	if !cmd.Bool("apply") {
		return json.NewEncoder(cmd.Writer).Encode(preview)
	}
	if cmd.String("backup") == "" {
		return fmt.Errorf("--apply requires --backup to retain the original export for rollback")
	}
	if err := storage.SaveSQLiteExport(ctx, cmd.String("source"), cmd.String("backup"), source.SHA256); err != nil {
		return err
	}
	gateway, err := configuredGateway()
	if err != nil {
		return err
	}
	receipt, applyErr := importKnowledge(ctx, gateway, source, options)
	if err := json.NewEncoder(cmd.Writer).Encode(struct {
		SourceSHA256       string `json:"source_sha256"`
		Backup             string `json:"backup"`
		DestinationProject string `json:"destination_project"`
		Checkout           string `json:"checkout"`
		Directory          string `json:"directory"`
		Imported           bool   `json:"imported"`
		FilesImported      bool   `json:"files_imported"`
		CountsImported     bool   `json:"counts_imported"`
		CountContributions int    `json:"count_contributions"`
		CleanupReady       bool   `json:"cleanup_ready"`
	}{source.SHA256, cmd.String("backup"), options.DestinationProject, options.Checkout, options.Directory, applyErr == nil, receipt.FilesImported, receipt.CountsImported, receipt.CountContributions, false}); err != nil {
		return err
	}
	return applyErr
}
