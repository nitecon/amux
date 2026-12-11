package main

import (
	"context"
	"fmt"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsSessionCommand() *cli.Command {
	return &cli.Command{Name: "session", Usage: "Inspect live enrolled sessions for a gateway project", Flags: []cli.Flag{
		&cli.BoolFlag{Name: "peers", Usage: "List current enrolled sessions across machines"},
		&cli.BoolFlag{Name: "json", Usage: "Output JSON"},
		&cli.StringFlag{Name: "project", Usage: "Gateway project (defaults to the bound worker or Amux-owned checkout)"},
	}, Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		if !cmd.Bool("peers") {
			return fmt.Errorf("use --peers to list live enrolled sessions")
		}
		project, _, err := tools.NativeSessionContext(ctx, cmd.String("project"), "", false)
		if err != nil {
			return err
		}
		gateway, err := configuredGateway()
		if err != nil {
			return err
		}
		peers, err := tools.SessionPeers(ctx, gateway, project)
		if err != nil {
			return err
		}
		if cmd.Bool("json") {
			return writeMemoryJSON(cmd, peers)
		}
		_, err = fmt.Fprint(cmd.Writer, tools.RenderSessionPeers(project, peers))
		return err
	}}
}
