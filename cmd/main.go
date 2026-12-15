package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/desktopapp"
	"github.com/nitecon/amux/memory"
	"github.com/nitecon/amux/providers/process"
	"github.com/nitecon/amux/storage"
	"github.com/nitecon/amux/tools"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v3"
)

var (
	version = "source"
)

func setLogger() {
	zerolog.TimeFieldFormat = time.RFC3339Nano
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
}
func main() {
	setLogger()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if os.Getenv(process.ManagedMCPEnv) == "1" {
		if err := newMCPCommand(&sdk.StdioTransport{}).Run(ctx, os.Args); err != nil {
			log.Error().Err(err).Msg("amux MCP")
			os.Exit(1)
		}
		return
	}
	// Managed MCP servers inherit this process's PATH, so only the parent reads it.
	process.UseLoginShellPath(ctx)
	root := newCommand()
	if err := root.Run(ctx, splitToolsShortValues(root, os.Args)); err != nil {
		log.Error().Err(err).Msg("amux")
		os.Exit(1)
	}
}

func newCommand() *cli.Command {
	cmd := &cli.Command{
		Name:    "amux",
		Usage:   "Run the Amux desktop, server, or headless client",
		Version: version,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "migrate", Usage: "Import a verified legacy export (memory or tools)"},
			&cli.StringFlag{Name: "source", Usage: "Standalone SQLite export for --migrate"},
			&cli.StringFlag{Name: "mapping", Usage: "Explicit JSON scope and record mappings for --migrate"},
			&cli.StringFlag{Name: "backup", Usage: "Protected rollback SQLite backup path for --migrate --apply"},
			&cli.BoolFlag{Name: "apply", Usage: "Apply the reviewed migration plan; otherwise preview only"},
			&cli.BoolFlag{
				Name:    "debug",
				Aliases: []string{"d"},
				Usage:   "Enable debug logging",
			},
		},
		Before: func(ctx context.Context, cmd *cli.Command) (context.Context, error) {
			for _, flag := range []string{"migrate", "source", "mapping", "backup", "apply"} {
				if cmd.IsSet(flag) && cmd.Args().Len() != 0 {
					return ctx, fmt.Errorf("--%s cannot be combined with another command or positional argument", flag)
				}
			}
			zerolog.SetGlobalLevel(zerolog.InfoLevel)
			if cmd.Bool("debug") {
				zerolog.SetGlobalLevel(zerolog.DebugLevel)
			}
			return ctx, nil
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.String("migrate") != "" {
				return migrateLegacy(ctx, cmd)
			}
			for _, flag := range []string{"source", "mapping", "backup", "apply"} {
				if cmd.IsSet(flag) {
					return fmt.Errorf("--%s requires --migrate", flag)
				}
			}
			return startDesktop(ctx, cmd)
		},
		Commands: []*cli.Command{updateCommand(), fleetCommand(), conversationCommand(), scheduleCommand(), tasksCommand(),
			toolsCommand(),
			memoryCommand(), serverCommand(), headlessCommand(), migrateCommand(),
		},
	}
	return cmd
}

func noArguments(cmd *cli.Command) error {
	if cmd.Args().Len() != 0 {
		return fmt.Errorf("unexpected argument %q", cmd.Args().First())
	}
	return nil
}

func startDesktop(ctx context.Context, cmd *cli.Command) error {
	if err := noArguments(cmd); err != nil {
		return err
	}
	return desktopapp.Run(ctx, os.Args[1:])
}

func migrateLegacy(ctx context.Context, cmd *cli.Command) error {
	if err := noArguments(cmd); err != nil {
		return err
	}
	if cmd.String("migrate") == "tools" {
		return migrateKnowledge(ctx, cmd)
	}
	if cmd.String("migrate") != "memory" {
		return fmt.Errorf("unsupported migration %q", cmd.String("migrate"))
	}
	if cmd.String("source") == "" || cmd.String("mapping") == "" {
		return fmt.Errorf("memory migration requires --source and --mapping")
	}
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

func requiredOperand(cmd *cli.Command, label string) error {
	if cmd.NArg() == 1 {
		return nil
	}
	message := fmt.Sprintf("error: the following required arguments were not provided:\n  <%s>", label)
	if cmd.NArg() > 1 {
		message = fmt.Sprintf("error: unexpected argument '%s' found", cmd.Args().Get(1))
	}
	if _, err := fmt.Fprintf(cmd.ErrWriter, "%s\n\nUsage: %s <%s>\n\nFor more information, try '--help'.\n", message, cmd.FullName(), label); err != nil {
		return err
	}
	return cli.Exit("", 2)
}
