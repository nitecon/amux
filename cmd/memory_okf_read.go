package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/memory"
	"github.com/urfave/cli/v3"
)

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
