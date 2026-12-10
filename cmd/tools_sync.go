package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsSyncCommand() *cli.Command {
	return &cli.Command{Name: "sync", Usage: "Synchronize skills, commands and agents with the gateway", Commands: []*cli.Command{
		{Name: "push", Usage: "Upload a skill, command or agent", ArgsUsage: "PATH", Flags: []cli.Flag{&cli.StringFlag{Name: "kind", Required: true}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			out, err := tools.SyncPush(ctx, g, cmd.String("directory"), cmd.Args().First(), cmd.String("kind"))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.Writer, out)
			return err
		}},
		{Name: "pull", Usage: "Download a named resource into a directory", ArgsUsage: "NAME", Flags: []cli.Flag{&cli.StringFlag{Name: "destination"}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			out, err := tools.SyncPull(ctx, g, cmd.String("directory"), cmd.Args().First(), cmd.String("destination"))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.Writer, out)
			return err
		}},
		{Name: "list", Usage: "List resources in the global gateway catalog", Flags: []cli.Flag{&cli.StringFlag{Name: "kind", Value: "all"}}, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := noArguments(cmd); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			items, err := tools.SyncList(ctx, g, cmd.String("kind"))
			if err != nil {
				return err
			}
			return writeMemoryJSON(cmd, items)
		}},
		{Name: "delete", Usage: "Delete a named gateway resource", ArgsUsage: "NAME", Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := exactArguments(cmd, 1); err != nil {
				return err
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			if err = tools.SyncDelete(ctx, g, cmd.Args().First()); err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.Writer, "Deleted", cmd.Args().First())
			return err
		}},
		{Name: "all", Usage: "Sync immediate skill directories and Markdown commands plus ~/.agentic/agents or ~/.claude/agents", ArgsUsage: "[PATH]", Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() > 1 {
				return fmt.Errorf("unexpected argument %q", cmd.Args().Get(1))
			}
			g, err := configuredGateway()
			if err != nil {
				return err
			}
			out, opErr := tools.SyncAll(ctx, g, cmd.String("directory"), cmd.Args().First())
			if out != "" {
				if _, err = io.WriteString(cmd.Writer, out+"\n"); err != nil {
					return err
				}
			}
			return opErr
		}},
	}}
}
