package main

import (
	"context"
	"fmt"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nitecon/amux/mcp"
	"github.com/nitecon/amux/worker/identity/agent"
	"github.com/urfave/cli/v3"
)

// newMCPCommand defines the managed MCP subprocess arguments.
func newMCPCommand(transport sdk.Transport) *cli.Command {
	return &cli.Command{
		Name:  "mcp",
		Usage: "Run the managed Amux MCP server",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "project", Usage: "bound project identifier"},
			&cli.StringFlag{Name: "conversation", Usage: "bound conversation UUID"},
			&cli.BoolFlag{Name: "standalone", Usage: "server-backed own conversation for a registered agent"},
			&cli.StringFlag{Name: "session", Usage: "bound agent session UUID"},
			&cli.StringFlag{Name: "instance", Usage: "bound agent instance UUID"},
			&cli.StringFlag{Name: "provider", Usage: "bound native provider"},
			&cli.StringFlag{Name: "os", Usage: "bound agent OS"},
			&cli.StringFlag{Name: "goal", Usage: "selected task goal for this conversation"},
			&cli.StringFlag{Name: "directory", Usage: "saved checkout directory"},
			&cli.StringFlag{Name: "worker-journal", Hidden: true},
			&cli.StringFlag{Name: "worker-run", Hidden: true},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 0 {
				return fmt.Errorf("unexpected MCP arguments")
			}
			binding := mcp.Binding{
				Project: cmd.String("project"), ConversationID: cmd.String("conversation"),
				JournalPath: cmd.String("worker-journal"), RunID: cmd.String("worker-run"),
				Standalone: cmd.Bool("standalone"),
				Origin: agent.Origin{SessionID: cmd.String("session"), InstanceID: cmd.String("instance"),
					Provider: cmd.String("provider"), OS: cmd.String("os")},
			}
			for _, name := range []string{"project", "conversation", "session", "instance", "provider", "os", "goal", "standalone", "worker-journal", "worker-run"} {
				binding.Native = binding.Native || cmd.IsSet(name)
			}
			if cmd.IsSet("directory") {
				directory := cmd.String("directory")
				binding.Directory = &directory
			}
			if cmd.IsSet("goal") {
				goal := cmd.String("goal")
				binding.Goal = &goal
			}
			return mcp.Start(ctx, transport, binding)
		},
	}
}
