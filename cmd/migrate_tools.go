package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func migrateKnowledge(ctx context.Context, cmd *cli.Command) error {
	if cmd.String("source") == "" || cmd.String("mapping") == "" {
		return fmt.Errorf("tools migration requires --source and --mapping")
	}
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
	receipt, applyErr := tools.ImportKnowledgeWithAccess(ctx, gateway, source, options)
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
