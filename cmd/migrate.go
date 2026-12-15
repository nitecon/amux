package main

import (
	"context"

	"github.com/nitecon/amux/conversation"
	"github.com/urfave/cli/v3"
)

func migrateCommand() *cli.Command {
	return &cli.Command{Name: "migrate", Usage: "Migrate data from earlier Amux releases", Commands: []*cli.Command{{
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
