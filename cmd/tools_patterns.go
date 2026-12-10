package main

import (
	"context"
	"fmt"
	"io"

	"github.com/nitecon/amux/tools"
	"github.com/urfave/cli/v3"
)

func toolsPatternsCommand() *cli.Command {
	file := func() cli.Flag { return &cli.StringFlag{Name: "file", Required: true, Usage: "Checkout pattern file"} }
	validate := &cli.Command{Name: "validate", Usage: "Validate an offline pattern file", Flags: []cli.Flag{file()}, Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		patterns, err := tools.LoadPatterns(ctx, cmd.String("directory"), cmd.String("file"), tools.PatternOverrides{})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.Writer, "valid pattern publish file: %d pattern(s)\n", len(patterns))
		return err
	}}
	preview := &cli.Command{Name: "preview", Usage: "Preview an offline pattern file", Flags: patternSourceFlags(), Action: func(ctx context.Context, cmd *cli.Command) error {
		if err := noArguments(cmd); err != nil {
			return err
		}
		o := patternSourceOverrides(cmd)
		patterns, err := tools.LoadPatterns(ctx, cmd.String("directory"), cmd.String("file"), o)
		if err != nil {
			return err
		}
		output, err := tools.PreviewPatterns(patterns)
		if err != nil {
			return err
		}
		_, err = io.WriteString(cmd.Writer, output)
		return err
	}}
	return &cli.Command{Name: "patterns", Usage: "Inspect and publish patterns", Commands: append(append([]*cli.Command{validate, preview}, patternRemoteCommands()...), patternCatalogCommands()...)}
}

func patternSourceFlags() []cli.Flag {
	return []cli.Flag{&cli.StringFlag{Name: "file", Required: true, Usage: "Checkout pattern file"}, &cli.StringFlag{Name: "title"}, &cli.StringFlag{Name: "slug"}, &cli.StringFlag{Name: "summary"}, &cli.StringSliceFlag{Name: "label"}, &cli.StringSliceFlag{Name: "category"}, &cli.StringFlag{Name: "version", Value: "latest"}, &cli.StringFlag{Name: "state", Value: "active"}, &cli.StringFlag{Name: "author"}}
}
func patternSourceOverrides(cmd *cli.Command) tools.PatternOverrides {
	o := tools.PatternOverrides{Labels: cmd.StringSlice("label"), Categories: cmd.StringSlice("category"), Version: cmd.String("version"), State: cmd.String("state")}
	for _, p := range []struct {
		name string
		dst  **string
	}{{"title", &o.Title}, {"slug", &o.Slug}, {"summary", &o.Summary}, {"author", &o.Author}} {
		if cmd.IsSet(p.name) {
			v := cmd.String(p.name)
			*p.dst = &v
		}
	}
	return o
}
