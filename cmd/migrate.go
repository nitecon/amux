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
	"github.com/urfave/cli/v3"
)

func migrateLegacy(ctx context.Context, cmd *cli.Command) error {
	if err := noArguments(cmd); err != nil {
		return err
	}
	if cmd.String("migrate") != "memory" {
		return fmt.Errorf("unsupported migration %q", cmd.String("migrate"))
	}
	if cmd.String("source") == "" || cmd.String("mapping") == "" {
		return fmt.Errorf("memory migration requires --source and --mapping")
	}
	file, err := os.Open(cmd.String("mapping"))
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
	var options memory.LegacyImportOptions
	if err := decoder.Decode(&options); err != nil {
		return fmt.Errorf("read explicit migration mappings: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("mapping must contain one JSON object")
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
		return fmt.Errorf("--apply requires --backup to retain the original export and history")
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
